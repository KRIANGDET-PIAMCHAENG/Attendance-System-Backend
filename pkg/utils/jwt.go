package utils

import (
	"log"
	"os"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Struct สำหรับ Payload ใน Token
type MyCustomClaims struct {
	UserID string   `json:"id"`
	Roles  []string `json:"roles"`
	jwt.RegisteredClaims
}

// 🚩 ฟังก์ชันช่วยอ่าน Secret Key (เพื่อให้อ่านค่าหลังจากโหลด .env แล้ว)
// ไม่มี fallback secret ฝังในซอร์สแล้ว — main.go เช็คตอน startup ว่าต้องตั้ง JWT_SECRET ไว้ก่อนเสมอ
// (log.Fatal ตรงนี้เป็น safety net เผื่อมีจุดเรียกอื่นที่ข้าม main.go ไป)
func getSecretKey() []byte {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		log.Fatal("❌ Error: JWT_SECRET is not set in env")
	}
	return []byte(secret)
}

// AccessTokenTTL อายุของ access token
//
// 🚩 แก้ (2026-08-22): เดิม 24 ชม. — token หลุดแล้วใช้ได้ยาว และเพิกถอนไม่ได้เลย
// (JWT ไม่มีสถานะฝั่ง server) ตอนนี้มี refresh token ต่ออายุให้เงียบๆ แล้ว จึงย่น
// ให้สั้นได้ ความเสียหายตอน token หลุดลดลงมาก ผู้ใช้ก็ไม่รู้สึกอะไรเพราะไม่ต้อง
// ล็อกอินใหม่ (ดู internal/repository/session_repo.go)
const AccessTokenTTL = 15 * time.Minute

// GenerateToken สร้าง Token ใหม่
func GenerateToken(roles []string, id string) (string, error) {
	claims := MyCustomClaims{
		UserID: id,
		Roles:  roles,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(AccessTokenTTL)),
			Issuer:    "my-app",
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	// 🚩 เรียก getSecretKey() แทนตัวแปร Global
	return token.SignedString(getSecretKey())
}

// ValidateToken ตรวจสอบ Token
func ValidateToken(tokenString string) (*MyCustomClaims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &MyCustomClaims{}, func(token *jwt.Token) (interface{}, error) {
		// 🚩 เรียก getSecretKey() ตรงนี้ด้วย
		return getSecretKey(), nil
	})

	if err != nil {
		return nil, err
	}

	if claims, ok := token.Claims.(*MyCustomClaims); ok && token.Valid {
		return claims, nil
	}

	return nil, err
}