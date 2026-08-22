package repository

import (
	"errors"
	"time"

	"gorm.io/gorm"

	"my-app/internal/entity"
)

// ErrNoPermission: sentinel error ใช้ทั่วทั้ง package สำหรับกรณีไม่มีสิทธิ์ทำรายการ (handler เช็คด้วย errors.Is เพื่อตอบ 403 แทน 500)
var ErrNoPermission = errors.New("no permission to perform this action")

// ErrDuplicateUserID: user_id (เลขประจำตัวประชาชน) นี้มีอยู่ในระบบแล้ว (handler เช็คด้วย errors.Is เพื่อตอบ 409)
var ErrDuplicateUserID = errors.New("เลขประจำตัวประชาชนนี้มีอยู่ในระบบแล้ว")

// ErrDuplicateEmail: email นี้มีอยู่ในระบบแล้ว (handler เช็คด้วย errors.Is เพื่อตอบ 409)
// สำคัญ: ป้องกันด้วย เพราะ login (GetUserInfoByEmail) หาแค่ WHERE email = ? LIMIT 1 — ถ้าซ้ำจะสุ่มได้คนละบัญชี
var ErrDuplicateEmail = errors.New("อีเมลนี้มีอยู่ในระบบแล้ว")

// IsLeaveOverdue: จุดรวมตรรกะเดียวว่าใบลาที่ pending ถือว่า "เลยกำหนด" (overdue) หรือไม่
// (เดิมกระจาย copy กันหลายจุดใน leave_handler.go / leave_approval_repo.go / personnel_repo.go —
// บางจุด (personnel_repo.go) ลืมเช็ค allow-retroactive ทำให้ผลไม่ตรงกันระหว่างมุมมองพนักงาน/หัวหน้า)
// เกณฑ์: pending + วันเริ่มลาผ่านไปแล้ว + leave type นั้นไม่อนุญาตให้ลาย้อนหลัง (allow-retroactive = false)
func IsLeaveOverdue(status string, dateFrom time.Time, allowRetroactive bool) bool {
	return status == "pending" && dateFrom.Before(time.Now()) && !allowRetroactive
}

// GetLeaveRetroactiveMap ดึง config "leave_config" ทั้งก้อนมาเป็น map[ชื่อประเภทลา]allow-retroactive
// ใช้ตอนต้องเช็ค overdue ของใบลาหลายใบพร้อมกัน (เช่นหน้า list) จะได้ query ครั้งเดียวแทนที่จะ query ซ้ำทีละแถว
func GetLeaveRetroactiveMap(db *gorm.DB) map[string]bool {
	result := map[string]bool{}
	var cfg entity.SystemConfig
	if err := db.First(&cfg, "config_key = ?", "leave_config").Error; err != nil {
		return result // ไม่มี config เลย ถือว่าไม่มีประเภทไหนอนุญาตย้อนหลัง (ปลอดภัยไว้ก่อน)
	}
	for leaveType, raw := range cfg.ConfigValue {
		if m, ok := raw.(map[string]interface{}); ok {
			if v, ok := m["allow-retroactive"].(bool); ok {
				result[leaveType] = v
			}
		}
	}
	return result
}

// 🌟 1. สร้าง Struct ใหม่สำหรับตาราง Approvals
type AttendanceApproval struct {
	ID                  uint      `gorm:"primaryKey"`
	AttendanceRequestID uint      `gorm:"column:attendance_request_id"`
	ApproverID          string    `gorm:"column:approver_id"`
	ApproveRole         string    `gorm:"column:approve_role"`
	Status              string    `gorm:"column:status"`
	Reason              string    `gorm:"column:reason"`
	CreatedAt           time.Time `gorm:"column:created_at"`
}

// 🌟 2. อัปเดต Model ตัวเดิม ให้รู้จัก Approval
type AttendanceRequest struct {
	ID            uint      `gorm:"primaryKey"`
	UserID        string    `gorm:"column:user_id"`
	DateFrom      time.Time `gorm:"column:date_from"`
	DateTo        time.Time `gorm:"column:date_to"`
	StartTime     string    `gorm:"column:start_time"`
	EndTime       string    `gorm:"column:end_time"`
	Remark        string    `gorm:"column:remark"`
	SignaturePath string    `gorm:"column:signature_path"`
	Status        string    `gorm:"column:status;default:pending"`
	CreatedAt     time.Time `gorm:"column:created_at"`

	Attachments []AttendanceRequestAttachment `gorm:"foreignKey:AttendanceRequestID"`
	// เพิ่มบรรทัดนี้ลงไป (HasOne Relation)
	Approval    *AttendanceApproval           `gorm:"foreignKey:AttendanceRequestID"`
}

type AttendanceRequestAttachment struct {
    ID                  uint      `gorm:"primaryKey"`
    AttendanceRequestID uint      `gorm:"column:attendance_request_id"`
    FilePath            string    `gorm:"column:file_path"`
    OriginalName        string    `gorm:"column:original_name"`
    FileType            string    `gorm:"column:file_type"`
    FileSize            int64     `gorm:"column:file_size"`
    CreatedAt           time.Time `gorm:"column:created_at"`
}

// ==========================================
// Struct สำหรับตอบกลับ (Response) ให้ตรงกับ Mock Data
// ==========================================

// สำหรับเส้น /pending
type PendingAttendanceResponse struct {
    ID        string    `json:"id"`
    DateStart time.Time `json:"date-start"`
    DateEnd   time.Time `json:"date-end"`
}

// สำหรับเส้น /recent
type RecentAttendanceResponse struct {
    ID        string    `json:"id"`
    DateStart time.Time `json:"date-start"`
    DateEnd   time.Time `json:"date-end"`
    Approved  bool      `json:"approved"`
}

type CompanyHoliday struct {
	ID          uint      `gorm:"primaryKey"`
	HolidayDate time.Time `gorm:"column:holiday_date"`
	Description string    `gorm:"column:description"`
	Year        int       `gorm:"column:year"`
	// 🚩 (2026-08-22) วันที่อยู่ในตารางวันหยุด แต่องค์กรทำงานตามปกติ (เช่น วันแรงงาน
	// ซึ่ง BOT API นับเป็นวันหยุดสถาบันการเงิน แต่มหาวิทยาลัยไม่หยุด)
	IsWorkingDay bool `gorm:"column:is_working_day"`
}