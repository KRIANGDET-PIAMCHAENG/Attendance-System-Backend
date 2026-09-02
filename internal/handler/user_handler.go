package handler

import(
    "errors"
    "log"
	"net/http"
	"my-app/internal/repository"
	"github.com/gin-gonic/gin"
	"my-app/pkg/utils"
	"fmt"
	"time"
	"sort"
	"os"
	"path/filepath"
	"github.com/google/uuid"
	"strconv"
)

type UserHandler struct {
	repo     *repository.UserRepo
	sessions *repository.SessionRepo
}

func NewUserHandler(repo *repository.UserRepo, sessions *repository.SessionRepo) *UserHandler {
	return &UserHandler{repo: repo, sessions: sessions}
}

// deviceInfoOf แยกว่า request มาจากเว็บหรือแอป — ใช้ตั้งอายุ refresh token
// (เว็บสั้นกว่าเพราะเสี่ยง XSS มากกว่า) และโชว์ในหน้า "อุปกรณ์ที่ลงชื่อเข้าใช้"
func deviceInfoOf(c *gin.Context) string {
	if d := c.GetHeader("X-Client-Platform"); d != "" {
		return d
	}
	return "unknown"
}

// refreshTokenFrom อ่าน refresh token จาก cookie ก่อน (ฝั่งเว็บ ซึ่ง JS อ่านไม่ได้
// = ปลอดภัยกว่า) ถ้าไม่มีค่อยดูใน body (ฝั่งแอป ซึ่งเก็บใน secure storage ของ OS)
func refreshTokenFrom(c *gin.Context, bodyToken string) string {
	if ck, err := c.Cookie(refreshCookieName); err == nil && ck != "" {
		return ck
	}
	return bodyToken
}

const refreshCookieName = "refresh_token"

// setRefreshCookieIfWeb ตั้ง httpOnly cookie ให้เฉพาะ client ที่เป็นเว็บ
// httpOnly = JavaScript อ่านไม่ได้ -> XSS ขโมย refresh token ไปไม่ได้
// (ฝั่งแอปไม่ต้องใช้ cookie เพราะเก็บใน Keychain/Keystore ซึ่งปลอดภัยกว่าอยู่แล้ว)
func setRefreshCookieIfWeb(c *gin.Context, token string) {
	if deviceInfoOf(c) != "web" {
		return
	}
	secure := c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https"
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(refreshCookieName, token, int(repository.RefreshTTLWeb.Seconds()), "/", "", secure, true)
}

func clearRefreshCookie(c *gin.Context) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(refreshCookieName, "", -1, "/", "", false, true)
}

// isAdminCaller เช็คว่า user ที่ login อยู่ (จาก JWT) มี role_type "admin" หรือไม่
func isAdminCaller(c *gin.Context) bool {
	rolesVal, exists := c.Get("user_roles")
	if !exists {
		return false
	}
	roles, ok := rolesVal.([]string)
	if !ok {
		return false
	}
	for _, r := range roles {
		if r == "admin" {
			return true
		}
	}
	return false
}

// restrictedRoleType เช็คว่า role_type นี้ต้องเป็น admin เท่านั้นถึงจะแตะได้
//
// 🚩 แก้ (2026-09-02) เดิมกัน `hr` ไว้ด้วย — ตามนโยบายใหม่ HR **เพิ่ม/ลบ role hr
// ให้คนอื่นได้** เหลือแค่ `admin` ที่ HR แตะไม่ได้ทุกกรณี
// (ตำแหน่งหลัก = main, ตำแหน่งเพิ่มเติม = special ก็อยู่ในขอบเขต HR อยู่แล้ว)
func restrictedRoleType(roleType string) bool {
	return roleType == "admin"
}

// callerID คืน user_id ของคนที่ login อยู่ (จาก JWT)
func callerID(c *gin.Context) string {
	if v, ok := c.Get("user_id"); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func (h *UserHandler) LoginWithGoogle(c *gin.Context) {
	// รับ Token จาก Frontend
	var input struct {
		Token string `json:"token" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(400, gin.H{"error": "Invalid JSON format"})
		return
	}

	// 1. Verify Google Token
	googleUser, err := utils.VerifyGoogleAccessToken(input.Token)
	if err != nil {
		c.JSON(401, gin.H{"error": "Invalid Google Access Token", "details": err.Error()})
		return
	}

	// 2. ดึงข้อมูล User จาก Database ด้วย Email
	// (ใช้ฟังก์ชัน GetUserInfoByEmail ที่มีอยู่แล้วใน Repo)
	userInfo, err := h.repo.GetUserInfoByEmail(googleUser.Email)
	if err != nil {
		// ถ้า Error แปลว่าหาไม่เจอ หรือ DB มีปัญหา
		c.JSON(401, gin.H{"error": "User not registered in our system"})
		return
	}

	// 3. ดึง Role ทั้งหมดของ User คนนี้ (สำคัญมาก! เพื่อเอาไปใส่ใน JWT)
	// สมมติว่าใน Repo มีฟังก์ชัน GetUserRoles(userID) ที่คืนค่า []string
	// *หมายเหตุ: ถ้ายังไม่มีฟังก์ชันนี้ใน Repo ให้ไปเพิ่มก่อนนะครับ (ดูโค้ดตัวอย่างด้านล่าง)
	roles, err := h.repo.GetUserRoles(userInfo.UserID) 
	if err != nil {
		// กรณีดึง Role ไม่ได้ ให้ถือว่า User ไม่มี Role หรือ Log error ไว้
		// แต่เพื่อให้ Login ผ่านได้ อาจจะให้ roles เป็น empty slice ไปก่อน
		log.Printf("Failed to get user roles: %v", err)
		roles = []string{} 
	}

	// 4. Update รูปโปรไฟล์ (ถ้ามี)
	if err := h.repo.UpdatePicture(googleUser.Email, googleUser.Picture); err != nil {
		log.Printf("Failed to update picture: %v", err)
		// ไม่ return error เพื่อให้ Login ต่อได้
	}

	// 5. ออก access + refresh token
	// 🚩 (2026-08-22) ทุก login method ต้องจบที่ IssueTokenPair ตัวนี้ — เพิ่มวิธี login
	// ใหม่ในอนาคต (KU SSO / LDAP) แค่เรียกตัวนี้ตอนท้าย ไม่ต้องแตะ logic session เลย
	pair, err := h.sessions.IssueTokenPair(userInfo.UserID, userInfo.Role, deviceInfoOf(c))
	if err != nil {
		c.JSON(500, gin.H{"error": "Internal server error: token generation failed"})
		return
	}

	// 6. ส่ง Response กลับไปให้ Frontend
	// เราอัปเดต picture ใน DB แล้ว ดังนั้นค่าใน userInfo.Picture (ถ้า Get มาใหม่) ก็น่าจะอัปเดตแล้ว
	// หรือจะส่ง googleUser.Picture กลับไปให้เลยก็ได้เพื่อความสดใหม่
	setRefreshCookieIfWeb(c, pair.RefreshToken)
	c.JSON(200, gin.H{
		"access_token":  pair.AccessToken,
		"refresh_token": pair.RefreshToken,
		"expires_in":    pair.ExpiresIn,
		"user": gin.H{
			"user_id": userInfo.UserID,
			"name":    userInfo.Name,
			"email":   userInfo.Email,
			"roles":   roles,              // ส่ง Role ทั้งหมดกลับไปด้วย
			"picture": googleUser.Picture, // ใช้รูปจาก Google ล่าสุด
		},
	})
}




// Refresh: POST /auth/refresh (ไม่ต้องมี access token — ใช้ refresh token อย่างเดียว)
//
// 🚩 (2026-08-22) หัวใจของระบบ session ใหม่: access token หมดอายุทุก 15 นาที
// client จะเรียกอันนี้ต่ออายุเงียบๆ ผู้ใช้ไม่ต้องล็อกอินใหม่ทุก 24 ชม. เหมือนเดิม
func (h *UserHandler) Refresh(c *gin.Context) {
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = c.ShouldBindJSON(&body) // ฝั่งเว็บไม่มี body (ใช้ cookie) — ไม่ error

	token := refreshTokenFrom(c, body.RefreshToken)

	pair, err := h.sessions.Rotate(token, deviceInfoOf(c))
	if err != nil {
		clearRefreshCookie(c)
		status := http.StatusUnauthorized
		if errors.Is(err, repository.ErrRefreshReused) {
			// ตรวจพบใช้ token ซ้ำ = โดนขโมย ทุก session ถูกเพิกถอนไปแล้ว
			status = http.StatusForbidden
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}

	setRefreshCookieIfWeb(c, pair.RefreshToken)
	c.JSON(200, gin.H{
		"access_token":  pair.AccessToken,
		"refresh_token": pair.RefreshToken,
		"expires_in":    pair.ExpiresIn,
	})
}

func (h *UserHandler) Logout(c *gin.Context) {
	// 🚩 (2026-08-22) เดิม logout ไม่ทำอะไรเลยฝั่ง server — token ที่ออกไปแล้วยังใช้ได้
	// จนหมดอายุ ตอนนี้เพิกถอน refresh token จริง ทำให้ต่ออายุไม่ได้อีก
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = c.ShouldBindJSON(&body)

	if token := refreshTokenFrom(c, body.RefreshToken); token != "" {
		_ = h.sessions.Revoke(token)
	}
	clearRefreshCookie(c)
	c.JSON(200, gin.H{"status": "logout ok"})
}

// GetActiveSessions: GET /api/sessions — หน้า "อุปกรณ์ที่ลงชื่อเข้าใช้"
func (h *UserHandler) GetActiveSessions(c *gin.Context) {
	sessions, err := h.sessions.ActiveSessions(c.GetString("user_id"))
	if err != nil {
		c.JSON(500, gin.H{"error": "ไม่สามารถดึงรายการอุปกรณ์ได้"})
		return
	}
	c.JSON(200, gin.H{"data": sessions})
}

// LogoutAllDevices: POST /api/sessions/revoke_all — ออกจากระบบทุกอุปกรณ์
func (h *UserHandler) LogoutAllDevices(c *gin.Context) {
	if err := h.sessions.RevokeAllForUser(c.GetString("user_id")); err != nil {
		c.JSON(500, gin.H{"error": "ไม่สามารถออกจากระบบทุกอุปกรณ์ได้"})
		return
	}
	clearRefreshCookie(c)
	c.JSON(200, gin.H{"status": "revoked"})
}

func (h *UserHandler) GetUserInfo(c *gin.Context) {
    // 🚩 ดึง user_id ที่ Middleware ฝากไว้ (แกะมาจาก Token)
    userID, exists := c.Get("user_id")
    if !exists {
        c.JSON(500, gin.H{"error": "User ID not found in context"})
        return
    }

    // เรียกใช้ Repo ด้วย ID ที่ได้จาก Token โดยตรง
    // ป้องกันการที่ User แอบเปลี่ยน ID ใน URL (BOLA Attack Prevention)
    userInfo, err := h.repo.GetUserInfo(userID.(string))
    if err != nil {
        c.JSON(404, gin.H{"error": "Profile not found"})
        return
    }

    c.JSON(200, userInfo)
}

// GetServerTime คืนเวลาปัจจุบันของเครื่อง server เอง (UTC) — ใช้แทน third-party time API
// ฝั่ง frontend ที่พึ่งพาไม่ได้ (timeapi.io เคยส่งเวลาผิดไปเกือบ 30 นาที)
func (h *UserHandler) GetServerTime(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"utc": time.Now().UTC().Format(time.RFC3339)})
}

func (h *UserHandler) InitInfo(c *gin.Context) {
    // 1. ดึง user_id จาก Middleware (Context)
    userID, exists := c.Get("user_id")
    if !exists {
        c.JSON(401, gin.H{"error": "Unauthorized: No user ID found"})
        return
    }

    // 2. เรียก Repo เพื่อดึงข้อมูลตั้งต้น
    initData, err := h.repo.GetInitInfo(userID.(string))
    if err != nil {
        c.JSON(500, gin.H{"error": "Failed to fetch initialization data"})
        return
    }

    // 3. ส่งข้อมูลกลับไปให้ Flutter
    c.JSON(200, initData)
}

func (h *UserHandler) GetAllUsers(c *gin.Context) {
	// เรียก Repository
	users, err := h.repo.GetAllUsers()
	if err != nil {
		c.JSON(500, gin.H{"error": "Failed to fetch users", "details": err.Error()})
		return
	}

	// ส่งกลับตามโครงสร้าง { "data": [ ... ] }
	c.JSON(200, gin.H{
		"data": users,
	})
}

func (h *UserHandler) GetAllRoles(c *gin.Context) {
	roles, err := h.repo.GetAllRoles()
	if err != nil {
		c.JSON(500, gin.H{"error": "Failed to fetch roles", "details": err.Error()})
		return
	}

	c.JSON(200, gin.H{
		"data": roles,
	})
}

func (h *UserHandler) GetUserLeaveQuotas(c *gin.Context) {
    // 🚩 แก้ไข: รับ ID จาก URL Parameter แทน (เช่น /api/leave/quotas/1250...)
    targetUserID := c.Param("id")

    // (Optional) คุณอาจจะอยากเช็คตรงนี้เพิ่มว่า คนที่เรียก (c.Get("user_id")) เป็น Admin จริงไหม
    // แต่ถ้าเชื่อใจ Middleware ก็ข้ามไปก่อนได้ครับ

    // เรียก Repository ด้วย ID ที่ส่งมา
    quotas, err := h.repo.GetLeaveQuotas(targetUserID)
    if err != nil {
        c.JSON(500, gin.H{"error": "Failed to fetch quotas"})
        return
    }

    // แปลงข้อมูลเป็น JSON Map เหมือนเดิม
    responseMap := make(map[string]float64)
    for _, q := range quotas {
        responseMap[q.TypeKey] = q.DaysAllowed
    }

    c.JSON(200, responseMap)
}

// ... (code เดิม)

func (h *UserHandler) UpdateUser(c *gin.Context) {
	// 1. รับ ID จาก URL (เช่น /api/users/55555...)
	id := c.Param("id")

	var req repository.UpdateUserRequest

	// 2. Bind JSON (เฉพาะ Body)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "Invalid JSON format", "details": err.Error()})
		return
	}

	// 3. ส่ง ID และ Struct ไป Repo
	err := h.repo.UpdateUserInfo(id, req)
	if err != nil {
		c.JSON(500, gin.H{"error": "Failed to update user", "details": err.Error()})
		return
	}

	c.JSON(200, gin.H{
		"status":  "success",
		"message": "User updated successfully",
	})
}

func (h *UserHandler) UpdateRole(c *gin.Context) {
	var req repository.UpdateRoleRequest

	// 1. แปลง JSON
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "Invalid JSON format", "details": err.Error()})
		return
	}

	// 2. เรียก Repo
	err := h.repo.UpdateRole(req)
	if err != nil {
		c.JSON(500, gin.H{"error": "Failed to update role", "details": err.Error()})
		return
	}

	// 3. ตอบกลับ
	c.JSON(200, gin.H{
		"status":  "success",
		"message": "Role updated successfully",
		"data":    req,
	})
}

// ... (code เดิม)

// 1. Handler Create User System
func (h *UserHandler) CreateUserSystem(c *gin.Context) {
	var req repository.CreateUserFullRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "Invalid JSON", "details": err.Error()})
		return
	}

	if err := h.repo.CreateUserFull(req); err != nil {
		if errors.Is(err, repository.ErrDuplicateUserID) || errors.Is(err, repository.ErrDuplicateEmail) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
			return
		}
		c.JSON(500, gin.H{"error": "Failed to create user", "details": err.Error()})
		return
	}
	c.JSON(201, gin.H{"status": "success", "message": "User created successfully"})
}

func (h *UserHandler) UpdateUserRoles(c *gin.Context) {
    id := c.Param("id")
    var req struct {
        Roles []string `json:"roles"`
    }

    if err := c.ShouldBindJSON(&req); err != nil {
        c.JSON(400, gin.H{"error": "Invalid JSON", "details": err.Error()})
        return
    }

    // 🚩 (2026-09-02) เดิมเส้นนี้ **ไม่ตรวจอะไรเลย** — HR ยิงมาก็ assign role
    // อะไรให้ใครก็ได้ รวมทั้ง admin และรวมทั้งให้ตัวเอง
    //
    // นโยบาย:
    //   - ห้ามแก้ตำแหน่งของ "ตัวเอง" ทุกกรณี ไม่ว่าจะเป็น admin หรือ HR
    //     (คนที่มีสิทธิ์แก้ role ไม่ควรยกระดับตัวเองได้)
    //   - HR มอบ role_type admin ให้ใครไม่ได้ (admin เท่านั้นที่ทำได้)
    if id == callerID(c) {
        c.JSON(http.StatusForbidden, gin.H{"error": "แก้ไขตำแหน่งของตัวเองไม่ได้"})
        return
    }
    if !isAdminCaller(c) {
        // มอบ admin ให้ใครไม่ได้
        if h.repo.ContainsRoleType(req.Roles, "admin") {
            c.JSON(http.StatusForbidden, gin.H{"error": "เฉพาะผู้ดูแลระบบเท่านั้นที่มอบตำแหน่งผู้ดูแลระบบได้"})
            return
        }
        // ...และ **ถอด** ของคนที่เป็น admin อยู่ก็ไม่ได้
        // เช็คแค่ชุดใหม่อย่างเดียวไม่พอ เพราะชุดใหม่ที่ "ไม่มี admin" คือการปลด
        // admin ออกพอดี -> HR จะปลดผู้ดูแลระบบทิ้งได้หมดทั้งระบบ
        if h.repo.UserHasRoleType(id, "admin") {
            c.JSON(http.StatusForbidden, gin.H{"error": "เฉพาะผู้ดูแลระบบเท่านั้นที่แก้ไขตำแหน่งของผู้ดูแลระบบได้"})
            return
        }
    }

    // 🚩 ส่ง req.Roles (ที่เป็น []string) ไปเลย
    if err := h.repo.UpdateUserRoles(id, req.Roles); err != nil {
        c.JSON(500, gin.H{"error": "Failed to update roles", "details": err.Error()})
        return
    }

    // 🚩 (2026-09-02) role ถูกฝังอยู่ใน claim ของ access token ด้วย
    // (middleware/rbac_middleware.go อ่านจาก claim ไม่ได้ query DB)
    // ถ้าไม่เตะ session เก่าทิ้ง เจ้าตัวจะยังใช้ "สิทธิ์ชุดเดิม" ได้จนกว่า access
    // token ใบปัจจุบันจะหมดอายุ (15 นาที) — ตอนถอดสิทธิ์นี่คือช่องโหว่ตรงๆ และ
    // ตอนเพิ่มสิทธิ์ก็ทำให้ผู้ใช้งงว่าทำไมเมนูใหม่ยังไม่มา
    //
    // เพิกถอน refresh token ทุกใบของเจ้าตัว -> request ถัดไปที่ token หมดอายุ
    // จะ refresh ไม่ผ่าน แอปพาไปหน้า login เอง พอล็อกอินใหม่ก็ได้สิทธิ์ชุดใหม่
    // ครบทั้ง claim และเมนู
    if err := h.sessions.RevokeAllForUser(id); err != nil {
        // เตะไม่สำเร็จไม่ใช่เหตุให้ถือว่าการอัปเดต role ล้มเหลว — role เปลี่ยนใน DB
        // ไปแล้ว ตอบ 500 กลับไปจะทำให้ฝั่งหน้าจอเข้าใจผิดว่าไม่ได้บันทึก
        // ที่แย่ที่สุดของการปล่อยผ่านคือเจ้าตัวใช้สิทธิ์เดิมต่ออีกไม่เกิน 15 นาที
        log.Printf("⚠️ UpdateUserRoles: เพิกถอน session ของ %s ไม่สำเร็จ — %v", id, err)
    }

    c.JSON(200, gin.H{"status": "success"})
}
// 3. Handler Update Max Leave
func (h *UserHandler) UpdateMaxLeave(c *gin.Context) {
	id := c.Param("id") // รับ ID จาก URL
	var req repository.MaxLeavePart
	
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "Invalid JSON", "details": err.Error()})
		return
	}

	if err := h.repo.UpdateUserMaxLeave(id, req); err != nil {
		c.JSON(500, gin.H{"error": "Failed to update leave quotas", "details": err.Error()})
		return
	}
	c.JSON(200, gin.H{"status": "success"})
}

// backend/internal/handler/user_handler.go

func (h *UserHandler) DeleteUser(c *gin.Context) {
	// สร้าง Struct สำหรับรับ JSON { "id": "..." }
	var req struct {
		ID string `json:"id" binding:"required"`
	}

	// Bind JSON จาก Body
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{
			"error":   "Invalid JSON format or missing 'id'",
			"details": err.Error(),
		})
		return
	}

	// เรียก Repo เพื่อลบ โดยใช้ req.ID ที่แกะได้
	if err := h.repo.DeleteUser(req.ID); err != nil {
		c.JSON(500, gin.H{
			"error":   "Failed to delete user",
			"details": err.Error(),
		})
		return
	}

	c.JSON(200, gin.H{
		"status":  "success",
		"message": "User deleted successfully",
	})
}

func (h *UserHandler) GetRolesWithSubordinatesHandler(c *gin.Context) {
	// เรียก Repo
	data, err := h.repo.GetRolesWithSubordinates()
	if err != nil {
		c.JSON(500, gin.H{
			"error":   "Failed to fetch roles and subordinates",
			"details": err.Error(),
		})
		return
	}

	// ส่งกลับเป็น JSON ตาม format ที่ Frontend ขอมาเป๊ะๆ
	// { "roles": [ ... ] }
	c.JSON(200, gin.H{
		"roles": data,
	})
}

// GetNonSubordinatesHandler ส่งรายชื่อพนักงานที่ยังไม่ได้เป็นลูกน้องของ Role นั้นกลับไป
func (h *UserHandler) GetNonSubordinatesHandler(c *gin.Context) {
	roleID := c.Param("id") // รับ {role-id} จาก URL

	data, err := h.repo.GetNonSubordinatesByRole(roleID)
	if err != nil {
		c.JSON(500, gin.H{
			"error":   "Failed to fetch potential members",
			"details": err.Error(),
		})
		return
	}

	// ส่งกลับตาม Format ที่เพื่อนขอเป๊ะๆ
	c.JSON(200, gin.H{
		"members": data,
	})
}

// UpdateRoleWithMembersHandler รับ Request มาอัปเดต Role
func (h *UserHandler) UpdateRoleWithMembersHandler(c *gin.Context) {
	var req repository.UpdateRoleFullRequest

	// 1. Bind JSON เข้า Struct
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "Invalid request body", "details": err.Error()})
		return
	}

	// 2. (Optional) รับ ID จาก URL มาทับใน Body เพื่อความชัวร์
	idFromURL := c.Param("id")
	if idFromURL != "" {
		req.ID = idFromURL
	}

	// 2.1 HR แก้ role_type admin ไม่ได้ ต้องเป็น admin เท่านั้น
	//
	// 🚩 (2026-09-02) เดิมตรวจแค่ `req.Type` (type **ใหม่** ที่ส่งมา) ไม่ได้ดู type
	// ปัจจุบันของ role นั้น -> HR หยิบ role ที่เป็น admin อยู่ แล้วส่ง type="main"
	// มาทับ ก็ผ่านได้ เท่ากับแก้ role ระดับ admin ได้ทางอ้อม ตอนนี้ตรวจทั้งสองฝั่ง
	currentType, _ := h.repo.GetRoleType(req.ID)
	if (restrictedRoleType(req.Type) || restrictedRoleType(currentType)) && !isAdminCaller(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "เฉพาะผู้ดูแลระบบเท่านั้นที่แก้ไขตำแหน่งผู้ดูแลระบบได้"})
		return
	}

	// 2.2 ห้ามเพิ่ม/ถอดตัวเองออกจาก role นี้ — เป็นอีกทางที่แก้ตำแหน่งตัวเองได้
	// (บล็อกเฉพาะเมื่อ "สมาชิกภาพของตัวเองเปลี่ยน" ยังแก้ชื่อ/สี/สมาชิกคนอื่นได้ปกติ)
	self := callerID(c)
	wasMember := h.repo.IsMemberOfRole(self, req.ID)
	willBeMember := false
	for _, m := range req.Members {
		if m.ID == self {
			willBeMember = true
			break
		}
	}
	if self != "" && wasMember != willBeMember {
		c.JSON(http.StatusForbidden, gin.H{"error": "แก้ไขตำแหน่งของตัวเองไม่ได้"})
		return
	}

	// 3. เรียก Repository
	err := h.repo.UpdateRoleWithMembers(req)
	if err != nil {
		c.JSON(500, gin.H{"error": "Failed to update role", "details": err.Error()})
		return
	}

	c.JSON(200, gin.H{"message": "Role updated successfully"})
}


// DeleteRoleRequest struct สำหรับรับค่า ID จาก Body
type DeleteRoleRequest struct {
	ID string `json:"id" binding:"required"`
}

// DeleteRoleHandler รับ Request ลบ Role
func (h *UserHandler) DeleteRoleHandler(c *gin.Context) {
	var req DeleteRoleRequest

	// รับค่า ID จาก Body (เพราะ Frontend ส่งมาเป็น data: {'id': ...})
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{
			"error":   "Invalid request body",
			"details": err.Error(),
		})
		return
	}

	// 🚩 HR ห้ามลบ role_type admin (เหมือนสร้าง/แก้) — role hr ลบได้แล้วตามนโยบายใหม่
	roleType, _ := h.repo.GetRoleType(req.ID)
	if restrictedRoleType(roleType) && !isAdminCaller(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "เฉพาะผู้ดูแลระบบเท่านั้นที่ลบตำแหน่งผู้ดูแลระบบได้"})
		return
	}

	// เรียก Repo เพื่อทำการลบ
	err := h.repo.DeleteRole(req.ID)
	if err != nil {
		c.JSON(500, gin.H{
			"error":   "Failed to delete role",
			"details": err.Error(),
		})
		return
	}

	c.JSON(200, gin.H{
		"message": "Role and its relationships deleted successfully",
		"deleted_id": req.ID,
	})
}

// CreateRoleHandler: POST /system/role/create
func (h *UserHandler) CreateRoleHandler(c *gin.Context) {
	var req repository.CreateRoleRequest

	// 1. รับ JSON
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// 1.1 HR สร้าง role_type admin ไม่ได้ ต้องเป็น admin เท่านั้น
	if restrictedRoleType(req.Type) && !isAdminCaller(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "เฉพาะผู้ดูแลระบบเท่านั้นที่สร้างตำแหน่งผู้ดูแลระบบได้"})
		return
	}

	// 2. เรียก Repository
	if err := h.repo.CreateRole(req); err != nil {
		fmt.Println("Bind Error:", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create role: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Role created successfully", "id": req.ID})
}


// GetAllMembersHandler: GET /system/user_management/members
func (h *UserHandler) GetAllMembersHandler(c *gin.Context) {
	members, err := h.repo.GetAllMembers()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch members"})
		return
	}

	// ส่งกลับในรูปแบบ { "members": [...] } ตามที่ขอ
	c.JSON(http.StatusOK, gin.H{
		"members": members,
	})
}

func (h *UserHandler) RecordAttendanceHandler(c *gin.Context) {
	var req repository.RecordAttendanceRequest

	// Bind JSON ตัวใหม่
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "Invalid Data", "details": err.Error()})
		return
	}

	userID := c.MustGet("user_id").(string)

	if err := h.repo.RecordAttendance(userID, req); err != nil {
		// 🚩 (2026-09-01) แยก "ผู้ใช้ทำผิดกติกา" ออกจาก "ระบบพัง"
		// เดิมเหมาเป็น 500 หมด แอปเลยขึ้น "เกิดข้อผิดพลาด" ทั้งที่เหตุผลจริง
		// (ลาทั้งวัน / ยังไม่ถึงเวลาเลิกงาน / เช็คอินไปแล้ว) บอกผู้ใช้ได้ตรงๆ
		var ruleErr *repository.AttendanceRuleError
		if errors.As(err, &ruleErr) {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": ruleErr.Reason})
			return
		}
		c.JSON(500, gin.H{"error": "Failed to record", "details": err.Error()})
		return
	}

	c.JSON(200, gin.H{"message": "Success", "timestamp": req.Timestamp})
}

// ฟังก์ชันช่วยแปลง Weekday เป็นภาษาไทย
func getThaiDOW(d time.Weekday) string {
	days := []string{"อาทิตย์", "จันทร์", "อังคาร", "พุธ", "พฤหัสบดี", "ศุกร์", "เสาร์"}
	return days[d]
}

func (h *UserHandler) GetMyAttendanceHistory(c *gin.Context) {
	userID := c.MustGet("user_id").(string)

	// 🚩 (2026-08-22) แบ่งหน้า — เดิมส่งประวัติทั้งหมดทีเดียว หน้าประวัติเลยกระตุกหนัก
	// ไม่ส่ง limit มา = ดึงทั้งหมด (client เก่ายังทำงานได้เหมือนเดิม)
	limit, _ := strconv.Atoi(c.Query("limit"))
	offset, _ := strconv.Atoi(c.Query("offset"))
	if limit < 0 {
		limit = 0
	}
	if offset < 0 {
		offset = 0
	}

	// 1. ดึงข้อมูลจากตาราง attendance (ข้อมูลการสแกนนิ้ว)
	records, err := h.repo.GetAttendanceHistory(userID, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	// 2. ดึงข้อมูลจากตาราง leave_requests (ข้อมูลการลางาน)
	leaves, _ := h.repo.GetApprovedLeavesForHistory(userID)

	// 3. เตรียม Struct สำหรับส่งเป็น JSON
	type ResponseItem struct {
		Date        string  `json:"date"`
		Dow         string  `json:"dow"`
		CheckIn     *string `json:"checkIn"`
		CheckOut    *string `json:"checkOut"`
		LeavePeriod string  `json:"leavePeriod"`
	}

	// 4. สร้าง Map เพื่อรวมข้อมูล (ใช้ Date เป็น Key)
	historyMap := make(map[string]ResponseItem)

	// 4.1 เอาข้อมูลการเข้างาน (Attendance) ยัดลง Map เป็นตัวตั้งต้น
	for _, r := range records {
		dateStr := r.Date.Format("2006-01-02")

		var checkInStr *string
		if r.CheckIn != nil && len(*r.CheckIn) >= 5 {
			ci := (*r.CheckIn)[:5]
			checkInStr = &ci
		}

		var checkOutStr *string
		if r.CheckOut != nil && len(*r.CheckOut) >= 5 {
			co := (*r.CheckOut)[:5]
			checkOutStr = &co
		}

		historyMap[dateStr] = ResponseItem{
			Date:        dateStr,
			Dow:         getThaiDOW(r.Date.Weekday()),
			CheckIn:     checkInStr,
			CheckOut:    checkOutStr,
			LeavePeriod: "NONE", // ตั้งเป็น NONE ไว้ก่อน
		}
	}

	// 4.2 เอาข้อมูลการลา (Leaves) มาผสมทับลงไป
	//
	// อ่านเวลาครึ่งวันจาก config ครั้งเดียวนอกลูป (ค่าเดียวกันทุกวันในรอบนี้)
	timeCfg := h.repo.AttendanceTimeConfig()
	morningEndMin := timeCfg.CheckOutLeaveTime.Minutes()   // ครึ่งเช้าจบเมื่อไหร่ (default 12:00)
	afternoonStartMin := timeCfg.CheckInLeaveTime.Minutes() // ครึ่งบ่ายเริ่มเมื่อไหร่ (default 13:00)

	for _, l := range leaves {
		// วนลูปตั้งแต่วันที่เริ่มลา จนถึง วันที่สิ้นสุดการลา
		for d := l.DateFrom; !d.After(l.DateTo); d = d.AddDate(0, 0, 1) {
			dateStr := d.Format("2006-01-02")
			
			// 🌟 คาดเดาประเภทการลาจากเวลา
			//
			// 🚩 แก้ (2026-09-01) เดิมฝังเลข 12 กับ 13 ไว้ตรงๆ ทั้งที่ config มี
			// check-out-leave-time (จบครึ่งเช้า) และ check-in-leave-time (เริ่มครึ่งบ่าย)
			// ให้ admin ตั้งอยู่แล้ว -> ย้ายเวลาครึ่งวันเป็น 11:30/12:30 หน้านี้จะจำแนกผิด
			// ในขณะที่หน้าเช็คอินของแอปใช้ค่าใหม่ถูกต้อง สองที่เลยไม่ตรงกัน
			//
			// และเทียบเป็น "นาทีรวม" ไม่ใช่ `.Hour()` เพราะของเดิมมีช่องโหว่:
			// ลาที่จบ 12:30 ตกไปเป็น FULL_DAY เงียบๆ (12 ไม่ <= 12 เป็นเท็จ… ที่จริง
			// จริง แต่ 12:59 ก็ยังนับเป็นครึ่งเช้าทั้งที่เลยเวลาไปแล้ว)
			period := "FULL_DAY"
			if l.DateFrom.Format("2006-01-02") == l.DateTo.Format("2006-01-02") {
				endMin := l.DateTo.Hour()*60 + l.DateTo.Minute()
				startMin := l.DateFrom.Hour()*60 + l.DateFrom.Minute()

				if endMin <= morningEndMin {
					period = "MORNING"
				} else if startMin >= afternoonStartMin {
					period = "AFTERNOON"
				}
			}

			// 🌟 สำคัญ: เช็คว่าวันนั้น "มีการสแกนนิ้ว" (อยู่ใน Map) หรือไม่
			if item, exists := historyMap[dateStr]; exists {
				// ถ้ามีการสแกนนิ้ว ถึงจะเอา LeavePeriod ไปแปะทับ
				item.LeavePeriod = period
				historyMap[dateStr] = item
			}
			// ❌ ลบ else ทิ้ง! ถ้าวันนั้นไม่ได้สแกนนิ้ว (เช่น ลาเต็มวันแล้วอยู่บ้าน) ก็ไม่ต้องโชว์ในประวัติการเข้างาน
		}
	}

	// 5. แปลง Map กลับมาเป็น Slice (Array)
	var result []ResponseItem
	for _, v := range historyMap {
		result = append(result, v)
	}

	// 6. เรียงลำดับวันที่จากใหม่ไปเก่า (DESC)
	sort.Slice(result, func(i, j int) bool {
		return result[i].Date > result[j].Date
	})

	// ถ้าไม่มีข้อมูล ให้ส่ง array เปล่าไปแทน null
	if result == nil {
		result = []ResponseItem{}
	}

	// ไม่ได้ขอแบ่งหน้า -> ส่ง array ดิบเหมือนเดิม (ไม่ทำ client เก่าพัง)
	if limit <= 0 {
		c.JSON(http.StatusOK, result)
		return
	}

	total, _ := h.repo.CountAttendanceHistory(userID)
	c.JSON(http.StatusOK, gin.H{
		"data":     result,
		"total":    total,
		"has-more": int64(offset+len(records)) < total,
	})
}

// [NEW] ฟังก์ชันเช็คสถานะ Check-In/Check-Out ของวันนี้ (เวอร์ชันเวลาไทย)
func (h *UserHandler) GetTodayAttendanceStatus(c *gin.Context) {
	userID := c.MustGet("user_id").(string)

	// 1. ล็อค Timezone เป็นเวลาประเทศไทย (UTC+7)
	loc, err := time.LoadLocation("Asia/Bangkok")
	if err != nil {
		// ถ้าโหลด Timezone ไม่ได้ (บางกรณีใน Docker ที่ไม่มี tzdata) ให้ fallback ใช้เวลาเครื่อง
		loc = time.Local
	}
	
	// ดึงเวลา "ปัจจุบัน" ตามเวลาไทย
	today := time.Now().In(loc)

	// 2. ไปดึงข้อมูลจาก Database
	record, err := h.repo.GetTodayAttendance(userID, today)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	// 3. ถ้ายังไม่มีข้อมูลของวันนี้
	if record == nil {
		c.JSON(http.StatusOK, gin.H{
			"checkIn":  nil,
			"checkOut": nil,
		})
		return
	}

	// 4. ตัด string เอาแค่ "HH:mm"
	var checkInStr *string
	if record.CheckIn != nil && len(*record.CheckIn) >= 5 {
		ci := (*record.CheckIn)[:5]
		checkInStr = &ci
	}

	var checkOutStr *string
	if record.CheckOut != nil && len(*record.CheckOut) >= 5 {
		co := (*record.CheckOut)[:5]
		checkOutStr = &co
	}

	c.JSON(http.StatusOK, gin.H{
		"checkIn":  checkInStr,
		"checkOut": checkOutStr,
	})
}

// ==========================================
// 1. GET /signature (ส่งเป็นไฟล์รูปกลับไปเลย)
// ==========================================
func (h *UserHandler) GetSignature(c *gin.Context) {
	userID := c.MustGet("user_id").(string)

	path, err := h.repo.GetSignaturePath(userID)
	if err != nil || path == nil || *path == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "ไม่พบลายเซ็น"})
		return
	}

	// เช็คว่าไฟล์มีอยู่จริงบน Server ไหม
	if _, err := os.Stat(*path); os.IsNotExist(err) {
		c.JSON(http.StatusNotFound, gin.H{"error": "ไฟล์ลายเซ็นสูญหาย"})
		return
	}

	// ส่งเป็น Byte Array ให้ Frontend โดยอัตโนมัติ (ตรงสเปค Frontend เป๊ะ)
	c.File(*path)
}

// ==========================================
// 2. PUT /signature/update (รับไฟล์มาเซฟ)
// ==========================================
func (h *UserHandler) UpdateSignature(c *gin.Context) {
	userID := c.MustGet("user_id").(string)

	file, err := c.FormFile("signature") // รับคีย์ชื่อ "signature"
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ไม่พบไฟล์ลายเซ็น"})
		return
	}

	// สร้าง Folder ย่อยตามปี/เดือน
	uploadDir := "uploads/signatures/" + time.Now().Format("2006/01")
	os.MkdirAll(uploadDir, os.ModePerm)

	// ตั้งชื่อไฟล์ใหม่ด้วย UUID
	ext := filepath.Ext(file.Filename)
	savePath := filepath.Join(uploadDir, uuid.New().String()+ext)

	// เซฟไฟล์ลง Server
	if err := c.SaveUploadedFile(file, savePath); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "บันทึกไฟล์ไม่สำเร็จ"})
		return
	}

	// อัปเดต Path ลง DB
	if err := h.repo.UpdateSignaturePath(userID, &savePath); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "อัปเดตฐานข้อมูลไม่สำเร็จ"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "อัปเดตลายเซ็นเรียบร้อย"})
}

func getWD() string {
    dir, _ := os.Getwd()
    return dir
}

// ==========================================
// 3. DELETE /signature/clear (ลบไฟล์และเคลียร์ DB)
// ==========================================
func (h *UserHandler) ClearSignature(c *gin.Context) {
	userID := c.MustGet("user_id").(string)

	path, err := h.repo.GetSignaturePath(userID)
    if err == nil && path != nil && *path != "" {
        // 🔍 ใส่ Log เช็ค Path เต็มๆ อีกรอบ
        log.Printf("Current Working Dir: %s", getWD()) // เดี๋ยวผมให้ฟังก์ชันเสริมด้านล่าง
        log.Printf("Attempting to delete file at: %s", *path)

        errRemove := os.Remove(*path) 
        if errRemove != nil {
            // 🚨 จุดสำคัญ: ดูว่ามันฟ้องว่าอะไร!
            log.Printf("❌ Remove failed: %v", errRemove)
        } else {
            log.Println("✅ File deleted successfully from disk")
        }
    }

	// อัปเดต DB ให้เป็น NULL
	if err := h.repo.UpdateSignaturePath(userID, nil); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "เคลียร์ฐานข้อมูลไม่สำเร็จ"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "ลบลายเซ็นเรียบร้อย"})
}

func (h *AttendanceReqHandler) CheckHoliday(c *gin.Context) {
	// รับวันที่จาก Query เช่น ?date=2026-04-13
	dateStr := c.Query("date") 
	
	if dateStr == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "กรุณาระบุวันที่ (date=YYYY-MM-DD)"})
		return
	}

	holidayName, err := h.repo.CheckHoliday(dateStr)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "ไม่สามารถตรวจสอบวันหยุดได้"})
		return
	}

	// ส่งกลับไปให้ Frontend
	c.JSON(http.StatusOK, gin.H{
		"date":         dateStr,
		"holiday_name": holidayName, // ถ้าเป็น nil ฝั่ง Gin จะแปลงเป็น null ให้เลย
	})
}

// [NEW] GET /api/attendance/filter_range
func (h *UserHandler) GetAttendanceFilterRangeHistory(c *gin.Context) {
	// ดึง userID จาก Token ที่ถูกฝากไว้ใน Middleware
	userID := c.MustGet("user_id").(string)

	// เรียก Repository
	res, err := h.repo.GetAttendanceFilterRangeHistory(userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch filter range", "details": err.Error()})
		return
	}

	// ส่งกลับในรูปแบบที่ Frontend ต้องการเป๊ะๆ 
	// { "start": "...", "end": "..." }
	c.JSON(http.StatusOK, res)
}

// GET /api/attendance/leave
func (h *UserHandler) GetLeaveCalendar(c *gin.Context) {
    userID := c.GetString("user_id")
    
    // 1. รับค่า year จาก Query
    yearStr := c.Query("year")
    year, err := strconv.Atoi(yearStr)
    
    // 🌟 ถ้าระบุปีไม่ได้ หรือไม่ได้ส่งมา ยึดตาม "เวลาปัจจุบัน" ทันที!
    if err != nil || year == 0 {
        year = time.Now().Year()
    }

    // 2. เรียก Repo ไปดึงข้อมูล
    res, err := h.repo.GetLeaveCalendarData(userID, year)
    if err != nil {
        c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
        return
    }

    // 3. ส่งกลับไปในรูปแบบ Map ที่มี Key เป็นวันที่
    c.JSON(http.StatusOK, gin.H{
        "data": res,
        "year": year,
    })
}