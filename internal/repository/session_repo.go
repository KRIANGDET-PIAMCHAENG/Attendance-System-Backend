package repository

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"my-app/pkg/utils"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// อายุ refresh token — แยกตาม platform เพราะเว็บเสี่ยงกว่า (XSS ใช้ session ได้
// แม้ขโมย token ไม่ได้) เลยตั้งให้สั้นกว่ามือถือ ตามที่ IG/FB ทำกัน
const (
	RefreshTTLMobile = 90 * 24 * time.Hour
	RefreshTTLWeb    = 14 * 24 * time.Hour

	// ช่วงผ่อนผันหลัง rotate — กัน race ตอนหลาย request/หลายแท็บยิง refresh พร้อมกัน
	// ถ้าไม่มีอันนี้ ตัวที่ยิงช้ากว่าจะถูกตีความว่า "token ถูกขโมย" แล้วเตะออกทุกเครื่อง
	// ทั้งที่เป็นแค่ผู้ใช้เปิดหลายแท็บ
	rotateGracePeriod = 30 * time.Second
)

var (
	ErrRefreshInvalid = errors.New("refresh token ไม่ถูกต้องหรือหมดอายุแล้ว")
	ErrRefreshReused  = errors.New("ตรวจพบการใช้ refresh token ซ้ำ ระบบได้ยกเลิกทุก session เพื่อความปลอดภัย")
)

type SessionRepo struct {
	db *gorm.DB
}

func NewSessionRepo(db *gorm.DB) *SessionRepo {
	return &SessionRepo{db: db}
}

type refreshTokenRow struct {
	ID         string     `gorm:"column:id"`
	UserID     string     `gorm:"column:user_id"`
	ExpiresAt  time.Time  `gorm:"column:expires_at"`
	RevokedAt  *time.Time `gorm:"column:revoked_at"`
	RotatedAt  *time.Time `gorm:"column:rotated_at"`
	DeviceInfo string     `gorm:"column:device_info"`
}

// TokenPair คือสิ่งที่ทุก login method ต้องคืนออกไป
type TokenPair struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int // อายุ access token (วินาที) ให้ client รู้ว่าควร refresh เมื่อไหร่
}

// newRefreshToken สร้าง random string (ไม่ใช่ JWT) เพื่อให้เพิกถอนได้จริง
func newRefreshToken() (raw string, hash string, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return "", "", err
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, hashToken(raw), nil
}

// hashToken — เก็บแค่ hash ลง DB (เหมือน password) ถ้า DB หลุดก็เอา token ไปใช้ไม่ได้
func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func refreshTTL(deviceInfo string) time.Duration {
	if deviceInfo == "web" {
		return RefreshTTLWeb
	}
	return RefreshTTLMobile
}

// IssueTokenPair — จุดร่วมจุดเดียวของทุก login method
// เพิ่มวิธี login ใหม่ (KU SSO / LDAP / username-password) = เรียกฟังก์ชันนี้ตอนท้าย
// ไม่ต้องแตะ logic refresh/rotate/revoke อะไรเลย
func (r *SessionRepo) IssueTokenPair(userID string, roles []string, deviceInfo string) (*TokenPair, error) {
	access, err := utils.GenerateToken(roles, userID)
	if err != nil {
		return nil, err
	}

	raw, hash, err := newRefreshToken()
	if err != nil {
		return nil, err
	}

	if err := r.db.Table("refresh_tokens").Create(map[string]interface{}{
		"id":          uuid.New().String(),
		"user_id":     userID,
		"token_hash":  hash,
		"expires_at":  time.Now().Add(refreshTTL(deviceInfo)),
		"device_info": deviceInfo,
		"created_at":  time.Now(),
	}).Error; err != nil {
		return nil, err
	}

	return &TokenPair{
		AccessToken:  access,
		RefreshToken: raw,
		ExpiresIn:    int(utils.AccessTokenTTL.Seconds()),
	}, nil
}

// Rotate ตรวจ refresh token แล้วออกคู่ใหม่ (ตัวเก่าใช้ไม่ได้อีก)
//
// ถ้าเจอ token ที่ถูก rotate ไปแล้วถูกนำมาใช้ซ้ำ (เกินช่วงผ่อนผัน) = มีคนขโมยไป
// -> เพิกถอนทุก session ของ user คนนั้นทันที (แบบเดียวกับที่ IG/FB ทำ)
func (r *SessionRepo) Rotate(rawToken string, deviceInfo string) (*TokenPair, error) {
	if rawToken == "" {
		return nil, ErrRefreshInvalid
	}

	var row refreshTokenRow
	err := r.db.Table("refresh_tokens").
		Where("token_hash = ?", hashToken(rawToken)).
		Scan(&row).Error
	if err != nil || row.ID == "" {
		return nil, ErrRefreshInvalid
	}

	now := time.Now()

	if row.RevokedAt != nil || now.After(row.ExpiresAt) {
		return nil, ErrRefreshInvalid
	}

	// เคยถูก rotate ไปแล้ว
	if row.RotatedAt != nil {
		// ยังอยู่ในช่วงผ่อนผัน = แค่หลาย request ยิงพร้อมกัน ไม่ใช่การขโมย
		// แต่ไม่ออกตัวใหม่ให้ (ให้ client ใช้ตัวที่ได้จาก request แรกแทน)
		if now.Sub(*row.RotatedAt) <= rotateGracePeriod {
			return nil, ErrRefreshInvalid
		}
		// เกินช่วงผ่อนผัน = น่าจะโดนขโมย -> เตะออกทุกเครื่อง
		r.RevokeAllForUser(row.UserID)
		return nil, ErrRefreshReused
	}

	roles, err := NewUserRepo(r.db).AllRole(row.UserID)
	if err != nil {
		roles = []string{}
	}

	var pair *TokenPair
	txErr := r.db.Transaction(func(tx *gorm.DB) error {
		// มาร์กตัวเก่าว่า rotate แล้ว (ยังไม่ revoke ทันที เพื่อให้ detect reuse ได้)
		if err := tx.Table("refresh_tokens").Where("id = ?", row.ID).
			Updates(map[string]interface{}{"rotated_at": now}).Error; err != nil {
			return err
		}

		raw, hash, err := newRefreshToken()
		if err != nil {
			return err
		}
		access, err := utils.GenerateToken(roles, row.UserID)
		if err != nil {
			return err
		}

		device := deviceInfo
		if device == "" {
			device = row.DeviceInfo
		}

		if err := tx.Table("refresh_tokens").Create(map[string]interface{}{
			"id":          uuid.New().String(),
			"user_id":     row.UserID,
			"token_hash":  hash,
			"expires_at":  now.Add(refreshTTL(device)),
			"device_info": device,
			"created_at":  now,
		}).Error; err != nil {
			return err
		}

		pair = &TokenPair{
			AccessToken:  access,
			RefreshToken: raw,
			ExpiresIn:    int(utils.AccessTokenTTL.Seconds()),
		}
		return nil
	})
	if txErr != nil {
		return nil, txErr
	}
	return pair, nil
}

// Revoke ยกเลิก refresh token ตัวเดียว (ใช้ตอน logout)
func (r *SessionRepo) Revoke(rawToken string) error {
	if rawToken == "" {
		return nil
	}
	return r.db.Table("refresh_tokens").
		Where("token_hash = ? AND revoked_at IS NULL", hashToken(rawToken)).
		Update("revoked_at", time.Now()).Error
}

// RevokeAllForUser เตะออกทุกอุปกรณ์ (ใช้ตอนตรวจพบ token ถูกขโมย / พนักงานลาออก / มือถือหาย)
func (r *SessionRepo) RevokeAllForUser(userID string) error {
	return r.db.Table("refresh_tokens").
		Where("user_id = ? AND revoked_at IS NULL", userID).
		Update("revoked_at", time.Now()).Error
}

// ActiveSessions รายการ session ที่ยังใช้งานได้ (สำหรับหน้า "อุปกรณ์ที่ลงชื่อเข้าใช้")
func (r *SessionRepo) ActiveSessions(userID string) ([]map[string]interface{}, error) {
	var rows []refreshTokenRow
	if err := r.db.Table("refresh_tokens").
		Where("user_id = ? AND revoked_at IS NULL AND rotated_at IS NULL AND expires_at > ?", userID, time.Now()).
		Order("created_at DESC").Find(&rows).Error; err != nil {
		return nil, err
	}

	out := []map[string]interface{}{}
	for _, row := range rows {
		out = append(out, map[string]interface{}{
			"id":          row.ID,
			"device-info": row.DeviceInfo,
			"expires-at":  row.ExpiresAt.Format(time.RFC3339),
		})
	}
	return out, nil
}

// CleanupExpired ลบ token ที่หมดอายุ/ถูกยกเลิกไปนานแล้ว (กันตารางบวม)
func (r *SessionRepo) CleanupExpired() error {
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	return r.db.Exec(
		"DELETE FROM refresh_tokens WHERE expires_at < ? OR (revoked_at IS NOT NULL AND revoked_at < ?)",
		time.Now(), cutoff,
	).Error
}
