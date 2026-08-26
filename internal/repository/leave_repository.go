package repository

import (
	"encoding/json"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"os"
	"time"

	"my-app/internal/entity"
)

// GetLeaveSettings ดึง leave_config เฉพาะประเภทลาที่ระบุ (ใช้เช็ค required-remark/required-evidence-file/
// request-need-signature ก่อนบันทึกใบลา — เดิม backend ไม่เช็คเลย พึ่ง frontend อย่างเดียว)
func (r *UserRepo) GetLeaveSettings(leaveType string) (entity.LeaveSettings, error) {
	var cfg entity.SystemConfig
	if err := r.db.First(&cfg, "config_key = ?", "leave_config").Error; err != nil {
		return entity.LeaveSettings{}, err
	}
	raw, ok := cfg.ConfigValue[leaveType]
	if !ok {
		return entity.LeaveSettings{}, fmt.Errorf("no leave_config entry for type %q", leaveType)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return entity.LeaveSettings{}, err
	}
	var settings entity.LeaveSettings
	if err := json.Unmarshal(b, &settings); err != nil {
		return entity.LeaveSettings{}, err
	}
	return settings, nil
}

type CreateLeaveRequest struct {
	LeaveType       string `form:"leave-type" binding:"required"`
	DateFrom        string `form:"date-from" binding:"required"`
	DateTo          string `form:"date-to" binding:"required"`
	FromDateMorning bool   `form:"from-date-morning"`
	ToDateMorning   bool   `form:"to-date-morning"`
	Remark          string `form:"remark"`
}

// โครงสร้างสำหรับรับข้อมูลจาก DB
type LeaveStatusRecord struct {
	ID        int       `gorm:"column:id"`
	LeaveType string    `gorm:"column:leave_type"`
	DateStart time.Time `gorm:"column:date_from"`
	Status    string    `gorm:"column:status"`
}

// เพิ่ม signaturePath *string เป็น Parameter ตัวที่ 3
func (r *UserRepo) SaveLeaveRequest(userID string, req CreateLeaveRequest, signaturePath *string) (int, error) {
	var id int

	dateFrom, err := time.Parse(time.RFC3339, req.DateFrom)
	if err != nil {
		return 0, errors.New("invalid date-from format")
	}

	dateTo, err := time.Parse(time.RFC3339, req.DateTo)
	if err != nil {
		return 0, errors.New("invalid date-to format")
	}

	// 🚩 แก้ (2026-08-13): ล็อกปีงบประมาณของคำขอไว้ตั้งแต่ตอนยื่น ไม่ recompute ตอนอนุมัติ
	// (ดูคอมเมนต์ที่คอลัมน์ budget_year ใน init_db.sql)
	// ยึดตาม "วันที่เริ่มลา" (dateFrom) ไม่ใช่วันที่กดส่งคำขอ — ปีงบของการลาต้องผูกกับวันที่
	// ลาจริง ไม่ใช่วันที่ยื่นเรื่อง (ยื่นล่วงหน้าข้ามรอบปีงบได้)
	// ⚠️ ข้อจำกัดที่ยังเหลือ: ถ้าคำขอเดียวคร่อม 2 ปีงบ (เช่น 20 ต.ค. – 10 พ.ย. เมื่อตัดรอบ
	// 1 พ.ย.) ตอนนี้ยังหักโควตาลงปีเดียวคือปีของ dateFrom ทั้งก้อน ยังไม่ได้แยกหักตามปี
	budgetYear, err := GetBudgetYear(r.db, dateFrom)
	if err != nil {
		return 0, errors.New("ไม่สามารถคำนวณปีงบประมาณได้")
	}

	// 🌟 เพิ่มคอลัมน์ signature_path เข้าไปใน SQL
	sql := `
		INSERT INTO leave_requests (
			user_id, leave_type, date_from, date_to,
			from_date_morning, to_date_morning, remark, signature_path, budget_year
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id
	`

	// 🌟 ส่งค่า signaturePath เข้าไปเป็น parameter ตัวที่ 8
	if err := r.db.Raw(sql,
		userID,
		req.LeaveType,
		dateFrom,
		dateTo,
		req.FromDateMorning,
		req.ToDateMorning,
		req.Remark,
		signaturePath,
		budgetYear,
	).Scan(&id).Error; err != nil {
		return 0, err
	}

	return id, nil
}

func (r *UserRepo) SaveLeaveAttachment(leaveID int, filePath string, fileName string, fileType string, fileSize int64) error {

	// 🌟 อัปเดตคำสั่ง SQL ให้ INSERT คอลัมน์ใหม่ลงไปด้วย
	sql := `
		INSERT INTO leave_attachments (
			leave_request_id, file_path, original_name, file_type, file_size
		) 
		VALUES ($1, $2, $3, $4, $5)
	`

	// 🌟 ส่งตัวแปร 5 ตัวเข้าไปให้ครบ
	if err := r.db.Exec(sql, leaveID, filePath, fileName, fileType, fileSize).Error; err != nil {
		return err
	}

	return nil
}

// ตรวจสอบว่ามีใบลาที่ซ้อนทับกันอยู่หรือไม่
// ValidateLeaveWithinCurrentBudgetYear เช็คว่าช่วงวันลาอยู่ใน "ปีงบประมาณปัจจุบัน" ทั้งหมด
//
// 🚩 เพิ่ม (2026-08-13): เดิมไม่มีการจำกัดเลย ยื่นลาปีไหนก็ได้ (ทั้งอดีต/อนาคต) ทำให้
//  1. คำขอที่คร่อมวันตัดรอบปีงบ ถูกหักโควตาลงปีเดียวทั้งก้อน (ยอดเพี้ยน)
//  2. ยื่นลาปีงบอนาคตที่ยังไม่ตั้งโควตา -> ค้างอนุมัติไม่ได้
//
// นโยบายที่ยืนยันแล้ว: ลาได้เฉพาะภายในปีงบประมาณปัจจุบันเท่านั้น
func (r *UserRepo) ValidateLeaveWithinCurrentBudgetYear(startDate, endDate string) error {
	from, err := time.Parse(time.RFC3339, startDate)
	if err != nil {
		return errors.New("รูปแบบวันที่เริ่มต้นไม่ถูกต้อง")
	}
	to, err := time.Parse(time.RFC3339, endDate)
	if err != nil {
		return errors.New("รูปแบบวันที่สิ้นสุดไม่ถูกต้อง")
	}

	_, periodStart, periodEnd, err := GetCurrentBudgetPeriod(r.db)
	if err != nil {
		return errors.New("ไม่สามารถตรวจสอบปีงบประมาณปัจจุบันได้")
	}

	f := dayOnly(from)
	t := dayOnly(to)
	if f.Before(periodStart) || t.After(periodEnd) {
		return fmt.Errorf(
			"สามารถยื่นคำขอลาได้เฉพาะภายในปีงบประมาณปัจจุบันเท่านั้น (%s ถึง %s)",
			periodStart.Format("02/01/2006"), periodEnd.Format("02/01/2006"),
		)
	}
	return nil
}

// ช่วงเวลาลาหนึ่งใบวัดเป็น "ช่องครึ่งวัน" นับจาก 1970-01-01 — เช้า = ช่องคู่, บ่าย = ช่องคี่
//
// 🚩 (2026-08-26) เดิมเทียบด้วย date_from/date_to เฉยๆ ทั้งที่ตาราง leave_requests
// เก็บ from_date_morning/to_date_morning ไว้อยู่แล้ว ผลคือ "ลาครึ่งเช้า" กับ
// "ลาครึ่งบ่าย" ของวันเดียวกันถูกมองว่าทับกัน ทั้งที่คนละครึ่งวันจริงๆ
//
//	from_date_morning = true  -> เริ่มเช้า  (วันแรกลาเต็มวัน)
//	from_date_morning = false -> เริ่มบ่าย  (วันแรกลาแค่ครึ่งหลัง)
//	to_date_morning   = true  -> จบตอนเช้า (วันสุดท้ายลาแค่ครึ่งแรก)
//	to_date_morning   = false -> จบตอนบ่าย (วันสุดท้ายลาเต็มวัน)
const leaveSlotSQL = `((%s::date - DATE '1970-01-01') * 2 + CASE WHEN %s THEN 0 ELSE 1 END)`

func leaveSlot(t time.Time, morning bool) int {
	epoch := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	days := int(t.Truncate(24*time.Hour).Sub(epoch).Hours() / 24)
	if morning {
		return days * 2
	}
	return days*2 + 1
}

// CheckOverlappingLeave ตอบว่าช่วงที่ขอมาทับกับใบลาเดิมของคนนี้ไหม
//
// excludeID > 0 = ไม่ต้องนับใบนั้น ใช้ตอน resend ซึ่งเป็นการยื่นใบเดิมซ้ำ
// ถ้าไม่กันไว้มันจะไปทับกับตัวเองเสมอ
func (r *UserRepo) CheckOverlappingLeave(
	userID string,
	startDate string, endDate string,
	fromMorning bool, toMorning bool,
	excludeID int,
) (bool, error) {
	// แปลง String เป็น time.Time ก่อน
	reqStart, err := time.Parse(time.RFC3339, startDate)
	if err != nil {
		return false, err
	}
	reqEnd, err := time.Parse(time.RFC3339, endDate)
	if err != nil {
		return false, err
	}

	newStart := leaveSlot(reqStart, fromMorning)
	newEnd := leaveSlot(reqEnd, toMorning)

	var count int
	// ลอจิก overlap: (เก่าเริ่ม <= ใหม่จบ) AND (เก่าจบ >= ใหม่เริ่ม) — แต่เทียบเป็น
	// ช่องครึ่งวันแทนวันเต็ม และต้องไม่นับใบลาที่ถูก rejected ไปแล้ว
	// (เพราะถ้าถูกปฏิเสธ เขาควรมีสิทธิ์ยื่นใหม่ได้)
	sql := fmt.Sprintf(`
		SELECT COUNT(*)
		FROM leave_requests
		WHERE user_id = $1
		  AND status != 'rejected'
		  AND ($4 = 0 OR id <> $4)
		  AND %s <= $2
		  AND %s >= $3
	`,
		fmt.Sprintf(leaveSlotSQL, "date_from", "from_date_morning"),
		fmt.Sprintf(leaveSlotSQL, "date_to", "to_date_morning"),
	)

	// สังเกตการส่ง Parameter: $2 คือช่องจบของคำขอใหม่, $3 คือช่องเริ่ม
	if err := r.db.Raw(sql, userID, newEnd, newStart, excludeID).Scan(&count).Error; err != nil {
		return false, err
	}

	return count > 0, nil // ถ้า count > 0 แปลว่ามีการซ้อนทับ
}

// GetLeaveDateRange อ่านช่วงวันของใบลาใบเดียว (ใช้ตอน resend ที่ไม่ให้แก้วันที่)
func (r *UserRepo) GetLeaveDateRange(userID string, leaveID int) (LeaveOccupiedRange, error) {
	var row LeaveOccupiedRange
	err := r.db.Table("leave_requests").
		Select("date_from, date_to, from_date_morning, to_date_morning, leave_type, status").
		Where("id = ? AND user_id = ?", leaveID, userID).
		Take(&row).Error
	return row, err
}

// LeaveOccupiedRange คือช่วงวันที่ถูกจองไว้แล้ว ใช้ให้ปฏิทินฝั่งแอปปิดวันตั้งแต่ต้นทาง
type LeaveOccupiedRange struct {
	DateFrom        time.Time `gorm:"column:date_from"`
	DateTo          time.Time `gorm:"column:date_to"`
	FromDateMorning bool      `gorm:"column:from_date_morning"`
	ToDateMorning   bool      `gorm:"column:to_date_morning"`
	LeaveType       string    `gorm:"column:leave_type"`
	Status          string    `gorm:"column:status"`
}

// GetOccupiedLeaveRanges คืนช่วงวันลาที่ยังมีผลอยู่ของผู้ใช้ (ไม่รวมที่ถูกปฏิเสธ)
//
// ใช้เกณฑ์เดียวกับ CheckOverlappingLeave เป๊ะๆ — ถ้าสองที่นี้หลุดจากกันเมื่อไหร่
// ปฏิทินจะปิดวันไม่ตรงกับที่ backend ยอมรับจริง ซึ่งงงกว่าไม่ปิดเลย
func (r *UserRepo) GetOccupiedLeaveRanges(userID string) ([]LeaveOccupiedRange, error) {
	var rows []LeaveOccupiedRange
	err := r.db.Table("leave_requests").
		Select("date_from, date_to, from_date_morning, to_date_morning, leave_type, status").
		Where("user_id = ? AND status <> ?", userID, "rejected").
		Order("date_from").
		Scan(&rows).Error
	return rows, err
}
// 1. Get Pending (ดึงเฉพาะใบลาที่ยังไม่ถึงเวลา หรือ ใบลาที่อนุญาตให้ลาย้อนหลังได้)
func (r *UserRepo) GetPendingLeaves(userID string) ([]LeaveStatusRecord, error) {
    var leaves []LeaveStatusRecord
    
    // 🌟 ท่าไม้ตาย CROSS JOIN เพื่ออ่านค่าจาก JSON ใน Postgres โดยตรง
    // เช็คว่า allow-retroactive เป็น true ใช่ไหม? ถ้าใช่ ก็ให้อยู่ใน pending ต่อไป
    sql := `SELECT lr.id, lr.leave_type, lr.date_from, lr.status 
            FROM leave_requests lr
            CROSS JOIN (SELECT config_value FROM system_configs WHERE config_key = 'leave_config') sc
            WHERE lr.user_id = $1 
              AND lr.status = 'pending' 
              AND (
                  CAST(sc.config_value->lr.leave_type->>'allow-retroactive' AS BOOLEAN) = true
                  OR lr.date_from >= CURRENT_TIMESTAMP
              )
            ORDER BY lr.date_from DESC`

    err := r.db.Raw(sql, userID).Scan(&leaves).Error
    return leaves, err
}

// 2. Get Recent (ดึงประวัติ และใบลาที่ "ไม่อนุญาตให้ลาย้อนหลัง" แล้วเลยเวลา)
func (r *UserRepo) GetRecentLeaves(userID string, startDate string, endDate string) ([]LeaveStatusRecord, error) {
    var leaves []LeaveStatusRecord

    // 🌟 ดักเปลี่ยนเป็น overdue เฉพาะใบที่ pending + เลยเวลา + allow-retroactive เป็น false
    query := `SELECT lr.id, lr.leave_type, lr.date_from, 
                CASE 
                    WHEN lr.status = 'pending' 
                         AND lr.date_from < CURRENT_TIMESTAMP 
                         AND CAST(sc.config_value->lr.leave_type->>'allow-retroactive' AS BOOLEAN) = false 
                    THEN 'overdue' 
                    ELSE lr.status 
                END as status
              FROM leave_requests lr
              CROSS JOIN (SELECT config_value FROM system_configs WHERE config_key = 'leave_config') sc
              WHERE lr.user_id = ? 
                AND (
                    lr.status != 'pending' 
                    OR (
                        lr.status = 'pending' 
                        AND lr.date_from < CURRENT_TIMESTAMP 
                        AND CAST(sc.config_value->lr.leave_type->>'allow-retroactive' AS BOOLEAN) = false
                    )
                )`

    args := []interface{}{userID}

    if startDate != "" {
        query += ` AND lr.date_from >= ?`
        args = append(args, startDate)
    }
    if endDate != "" {
        query += ` AND lr.date_from <= ?`
        args = append(args, endDate)
    }
    query += ` ORDER BY lr.date_from DESC`

    err := r.db.Raw(query, args...).Scan(&leaves).Error
    return leaves, err
}

// 3. หาช่วงวันที่ ที่เก่าที่สุดและใหม่ที่สุดของใบลายูสเซอร์คนนี้
func (r *UserRepo) GetLeaveFilterRange(userID string) (*time.Time, *time.Time, error) {
	var result struct {
		MinDate *time.Time `gorm:"column:min_date"`
		MaxDate *time.Time `gorm:"column:max_date"`
	}

	// หาค่าที่ต่ำสุดและสูงสุดจาก date_from ของยูสเซอร์คนนั้น
	sql := `SELECT MIN(date_from) as min_date, MAX(date_from) as max_date 
			FROM leave_requests 
			WHERE user_id = $1`

	err := r.db.Raw(sql, userID).Scan(&result).Error
	return result.MinDate, result.MaxDate, err
}

// 1. สร้าง Struct มารับข้อมูล
type LeaveDetailRecord struct {
	ID              int
	LeaveType       string
	DateFrom        time.Time
	DateTo          time.Time
	FromDateMorning bool
	ToDateMorning   bool
	Remark          string
	CreatedAt       time.Time
	Status          string
	// ฟิลด์จากตาราง leave_approvals (ใช้ Pointer เผื่อยังไม่มีคนมาอนุมัติ จะได้เป็น nil ได้)
	Approver      *string
	ApproveRole   *string
	ApproveReason *string
	ApproveDate   *time.Time

	AllowRetroactive bool `gorm:"column:allow_retroactive"`
}

type LeaveAttachmentRecord struct {
	OriginalName string `gorm:"column:original_name"`
	FilePath     string `gorm:"column:file_path"`
	FileType     string `gorm:"column:file_type"` // เพิ่ม tag
	FileSize     int64  `gorm:"column:file_size"` // เพิ่ม tag
}

// 2. ฟังก์ชัน GetLeaveDetail (ใช้ LEFT JOIN และหาผู้อนุมัติล่วงหน้า)
func (r *UserRepo) GetLeaveDetail(userID string, leaveID int) (*LeaveDetailRecord, []LeaveAttachmentRecord, error) {
	var detail LeaveDetailRecord

	err := r.db.Table("leave_requests lr").
        Select(`
            lr.id, lr.leave_type, lr.date_from, lr.date_to, 
            lr.from_date_morning, lr.to_date_morning, lr.remark, lr.created_at, lr.status,
            la.approver_name as approver, 
            la.approve_role, 
            la.reason as approve_reason, 
            la.created_at as approve_date,
            CAST(sc.config_value->lr.leave_type->>'allow-retroactive' AS BOOLEAN) as allow_retroactive
        `).
        Joins("CROSS JOIN (SELECT config_value FROM system_configs WHERE config_key = 'leave_config') sc").
        Joins("LEFT JOIN leave_approvals la ON la.leave_request_id = lr.id").
        Where("lr.id = ? AND lr.user_id = ?", leaveID, userID).
        Order("la.created_at DESC").
        First(&detail).Error

    if err != nil { return nil, nil, err }

	// 🌟 [NEW LOGIC แก้เรื่อง Pointer *string] 
	// เช็คว่า ApproveRole เป็น nil (คือ NULL ใน DB) หรือถ้าแกะค่ามาแล้วเป็น "" ให้ไปค้นหาตำแหน่งหัวหน้า
	if detail.ApproveRole == nil || *detail.ApproveRole == "" {
		var expectedRoleName string
		r.db.Table("subordinate_manager_roles smr").
			Select("r.role_name").
			Joins("JOIN role r ON smr.manager_role_id = r.role_id").
			Where("smr.subordinate_id = ? AND r.role_type = ?", userID, "main").
			Limit(1).
			Scan(&expectedRoleName)

		// ยัดค่ากลับไป โดยใส่ & นำหน้าเพื่อแปลง string เป็น *string
		if expectedRoleName != "" {
			detail.ApproveRole = &expectedRoleName
		}
	}

	// 2. ดึงข้อมูลไฟล์แนบ
	var attachments []LeaveAttachmentRecord
	r.db.Table("leave_attachments").
		Select("original_name, file_path, file_type, file_size"). 
		Where("leave_request_id = ?", leaveID).
		Find(&attachments)

	return &detail, attachments, nil
}

// สร้าง Struct ไว้รับค่าที่ Query ออกมา
type LeaveBalanceInfo struct {
	DaysUsed    float64 `gorm:"column:days_used"`
	DaysAllowed float64 `gorm:"column:days_allowed"`
}

// GetPendingLeaveDays รวมจำนวนวันลาของคำขอที่ "ยังรออนุมัติ" ของประเภทลานั้นในปีงบปัจจุบัน
//
// 🚩 เพิ่ม (2026-08-13): เดิมแบนเนอร์สิทธิ์ลาโชว์แค่ used ซึ่งเพิ่มตอนอนุมัติเท่านั้น
// พนักงานยื่นค้างไว้กี่ใบก็ยังเห็น "เหลือเต็มโควตา" แล้วยื่นเกินไปเรื่อยๆ จนไปตาย
// ตอนหัวหน้าอนุมัติ — ต้องนับคำขอที่ค้างอยู่ด้วยถึงจะสะท้อนความจริง
// ใช้ CalculateLeaveDays ตัวเดียวกับตอนอนุมัติ (ตัดเสาร์-อาทิตย์/วันหยุด) จะได้ไม่เพี้ยนกัน
func (r *UserRepo) GetPendingLeaveDays(userID string, leaveTypeStr string) (float64, error) {
	budgetYear, err := GetBudgetYear(r.db, time.Now())
	if err != nil {
		return 0, err
	}

	var rows []struct {
		DateFrom        time.Time `gorm:"column:date_from"`
		DateTo          time.Time `gorm:"column:date_to"`
		FromDateMorning bool      `gorm:"column:from_date_morning"`
		ToDateMorning   bool      `gorm:"column:to_date_morning"`
	}
	if err := r.db.Table("leave_requests").
		Select("date_from, date_to, from_date_morning, to_date_morning").
		Where("user_id = ? AND LOWER(leave_type) = LOWER(?) AND status = ? AND budget_year = ?",
			userID, leaveTypeStr, "pending", budgetYear).
		Find(&rows).Error; err != nil {
		return 0, err
	}

	total := 0.0
	for _, row := range rows {
		total += CalculateLeaveDays(r.db, row.DateFrom, row.DateTo, row.FromDateMorning, row.ToDateMorning)
	}
	return total, nil
}

// CalculateLeaveDaysFor คำนวณจำนวนวันลาจริงของช่วงวันที่ (ตัดเสาร์-อาทิตย์/วันหยุด)
// ให้ frontend เรียกใช้แทนการคำนวณเอง — เดิม frontend นับวันปฏิทินดิบ ทำให้ตัวเลข
// เตือน "จะเกินสิทธิ์กี่วัน" ไม่ตรงกับที่ backend หักจริงตอนอนุมัติ
func (r *UserRepo) CalculateLeaveDaysFor(fromStr, toStr string, fromAM, toAM bool) (float64, error) {
	from, err := time.Parse(time.RFC3339, fromStr)
	if err != nil {
		return 0, errors.New("รูปแบบวันที่เริ่มต้นไม่ถูกต้อง")
	}
	to, err := time.Parse(time.RFC3339, toStr)
	if err != nil {
		return 0, errors.New("รูปแบบวันที่สิ้นสุดไม่ถูกต้อง")
	}
	return CalculateLeaveDays(r.db, from, to, fromAM, toAM), nil
}

func (r *UserRepo) GetLeaveBalanceInfo(userID string, leaveTypeStr string) (float64, float64, error) {
	var typeID int

	// 1. หา ID จากตาราง leave_types โดยใช้ชื่อภาษาอังกฤษ (ป้องกัน case sensitive)
	if err := r.db.Table("leave_types").Select("id").Where("LOWER(name_en) = LOWER(?)", leaveTypeStr).Scan(&typeID).Error; err != nil || typeID == 0 {
		return 0, 0, errors.New("ไม่พบประเภทการลานี้ในระบบ")
	}

	// 2. คำนวณหา "ปีงบประมาณปัจจุบัน" แบบ Real-time
	currentYear, err := GetBudgetYear(r.db, time.Now())
	if err != nil {
		return 0, 0, errors.New("ไม่สามารถคำนวณปีงบประมาณได้")
	}

	// 3. ดึงโควต้าวันลาของ User คนนี้ เฉพาะปีงบประมาณปัจจุบันเท่านั้น!
	var balance LeaveBalanceInfo
	err = r.db.Table("leave_balances").
		Select("days_used, days_allowed").
		Where("user_id = ? AND leave_type_id = ? AND year = ?", userID, typeID, currentYear).
		First(&balance).Error

	if err != nil {
		// ถ้าหาไม่เจอ (เช่น เพิ่งขึ้นปีงบประมาณใหม่ แต่ระบบยังไม่ได้รันโควต้าให้)
		// เราสามารถ Return 0, 0 ไปก่อนเพื่อไม่ให้แอปฝั่ง Frontend พังครับ
		return 0, 0, nil
	}

	return balance.DaysUsed, balance.DaysAllowed, nil
}

// สร้าง Struct เพื่อรับไฟล์ใหม่ที่จะ Insert
type NewAttachment struct {
	FilePath     string
	OriginalName string
	FileType     string
	FileSize     int64
}

func (r *UserRepo) ResendLeaveRequest(userID string, leaveID int, remark string, oldFiles []string, signaturePath *string, newFiles []NewAttachment) error {
    return r.db.Transaction(func(tx *gorm.DB) error {
        // ==========================================
        // 1. อัปเดตข้อมูลใบลาหลัก (รีเซ็ตสถานะเป็น pending)
        // ==========================================
        updates := map[string]interface{}{
            "status": "pending",
            "remark": remark,
        }
        if signaturePath != nil {
            updates["signature_path"] = *signaturePath
        }

        if err := tx.Table("leave_requests").
            Where("id = ? AND user_id = ?", leaveID, userID).
            Updates(updates).Error; err != nil {
            return err
        }

        // ==========================================
        // 2. จัดการไฟล์เก่า (หาไฟล์ที่ต้อง "ลบทิ้ง")
        // ==========================================
        var filesToDelete []string

        // สร้าง Query สำหรับค้นหา (Find)
        findQuery := tx.Table("leave_attachments").Where("leave_request_id = ?", leaveID)
        
        // ถ้า Frontend ส่งชื่อไฟล์เก่าที่ "อยากเก็บไว้" มา ให้หาไฟล์ที่ "ไม่ได้อยู่ในลิสต์นี้" เพื่อเอาไปลบทิ้ง
        if len(oldFiles) > 0 {
            findQuery = findQuery.Where("original_name NOT IN ?", oldFiles)
        }
        // (แต่ถ้า oldFiles ว่างเปล่า = User กดลบไฟล์เดิมทิ้งหมด findQuery จะกวาดไฟล์ของใบลาใบนี้มาทั้งหมดตามปกติ)

        // ดึง path ของไฟล์ที่กำลังจะโดนลบออกมา (เพื่อเอาไปลบไฟล์จริง และเป็นเงื่อนไขลบใน DB)
        if err := findQuery.Pluck("file_path", &filesToDelete).Error; err != nil {
            return err
        }

        // 🌟 ท่าไม้ตายที่ชัวร์ที่สุด: ถ้ามีไฟล์ต้องลบ ให้ใช้ Exec (Raw SQL) สั่ง Delete เลย
        if len(filesToDelete) > 0 {
            // ลบออกจาก Database
            if err := tx.Exec("DELETE FROM leave_attachments WHERE file_path IN ?", filesToDelete).Error; err != nil {
                return err
            }

            // 🗑️ ลบไฟล์จริงออกจาก Server (Best Effort)
            for _, path := range filesToDelete {
                _ = os.Remove(path) 
            }
        }

        // ==========================================
        // 3. เพิ่มไฟล์ใหม่ (ถ้ามี) ลง Database
        // ==========================================
        for _, att := range newFiles {
            if err := tx.Table("leave_attachments").Create(map[string]interface{}{
                "leave_request_id": leaveID,
                "file_path":        att.FilePath,
                "original_name":    att.OriginalName,
                "file_type":        att.FileType,
                "file_size":        att.FileSize,
            }).Error; err != nil {
                return err
            }
        }

        return nil // จบ Transaction แบบสมบูรณ์!
    })
}


func (r *UserRepo) CancelLeaveRequest(userID string, leaveID int) error {
    // 🌟 เปลี่ยนจากการ DELETE เป็นการ UPDATE status 
    result := r.db.Table("leave_requests").
        Where("id = ? AND user_id = ?", leaveID, userID).
        Update("status", "canceled") // หรือใช้ "cancelled" ตามที่ตกลงกับ Frontend

    // เช็คว่า Database มี Error ไหม
    if result.Error != nil {
        return result.Error
    }

    // เช็คว่ามี record ถูกอัปเดตจริงๆ ไหม (ป้องกันคนส่ง ID มั่ว หรือพยายามยกเลิกใบลาของคนอื่น)
    if result.RowsAffected == 0 {
        return errors.New("ไม่พบใบลาดังกล่าว หรือคุณไม่มีสิทธิ์ยกเลิกใบลาของผู้อื่น")
    }

    return nil
}