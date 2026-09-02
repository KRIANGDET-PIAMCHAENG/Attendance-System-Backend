package repository

import (
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// กติกาการลงเวลาเข้า-ออกงาน — แหล่งความจริงเดียวของระบบ
//
// 🚩 (2026-09-01) ก่อนหน้านี้กติกาทั้งชุด **บังคับที่ปุ่มในแอปที่เดียว**
// (`_getButtonState()` ใน checkin_page.dart) ส่วน `RecordAttendance` รับ
// timestamp จาก client แล้วเขียนลงฐานตรงๆ ไม่ตรวจอะไรเลย ยิงจริงพิสูจน์แล้วว่า
// เช็คอินวันเสาร์ตี 3 / เช็คเอาท์ทั้งที่ไม่เคยเช็คอิน ผ่านหมด HTTP 200
//
// สองอย่างที่เปลี่ยนไปจากเดิม:
//  1. **ใช้เวลาของเซิร์ฟเวอร์** ไม่ใช่ timestamp ที่ client ส่งมา — ระบบลงเวลา
//     ที่ให้ผู้ถูกวัดเป็นคนบอกเวลาเองไม่มีความหมาย
//  2. ตรวจครบทุกเงื่อนไขก่อนเขียน: วันหยุด / เสาร์-อาทิตย์ / การลา / ช่วงเวลา
//
// ตารางที่บังคับ (workEnd = เวลาเลิกงานของวันนั้น):
//
//	           | ลาเต็มวัน | ไม่ลา / ลาครึ่งเช้า | ลาครึ่งบ่าย
//	 workEnd   |     -     |    check-out-time   | check-out-leave-time
//	 เช็คอิน    |  ไม่ได้   |   ได้ ถ้า now < workEnd
//	 เช็คเอาท์  |  ไม่ได้   |   ได้ ถ้าเช็คอินแล้ว และ now >= workEnd

// LeaveShape บอกว่าวันนั้นเจ้าตัวลาแบบไหน
type LeaveShape int

const (
	LeaveNone      LeaveShape = iota // ไม่ลา — ทำงานเต็มวัน
	LeaveFullDay                     // ลาทั้งวัน
	LeaveMorning                     // ลาครึ่งเช้า — เริ่มงานตอนบ่าย
	LeaveAfternoon                   // ลาครึ่งบ่าย — เลิกงานตอนเที่ยง
)

// AttendanceRuleError คือการปฏิเสธที่ "ผู้ใช้ทำผิดกติกา" ไม่ใช่ระบบพัง
// handler ใช้แยกว่าควรตอบ 422 (ผิดกติกา) แทน 500 (ระบบพัง)
type AttendanceRuleError struct{ Reason string }

func (e *AttendanceRuleError) Error() string { return e.Reason }

// leaveShapeOf หาว่าวันที่ระบุเจ้าตัวลาแบบไหน (ดูเฉพาะใบที่อนุมัติแล้ว)
//
// ความหมายของ from_date_morning / to_date_morning ในฐานข้อมูล:
//   - วันเริ่มลา + from_date_morning = false -> ลาเริ่มตอนบ่าย = วันนั้นทำงานเช้า (ลาครึ่งบ่าย)
//   - วันจบลา   + to_date_morning   = true  -> ลาจบตอนเที่ยง  = วันนั้นทำงานบ่าย (ลาครึ่งเช้า)
//
// ใบที่คร่อมหลายวัน วันตรงกลางถือเป็นลาเต็มวันเสมอ
func leaveShapeOf(db *gorm.DB, userID string, day time.Time) LeaveShape {
	type row struct {
		DateFrom        time.Time `gorm:"column:date_from"`
		DateTo          time.Time `gorm:"column:date_to"`
		FromDateMorning bool      `gorm:"column:from_date_morning"`
		ToDateMorning   bool      `gorm:"column:to_date_morning"`
	}

	dayStr := day.Format("2006-01-02")

	var rows []row
	db.Table("leave_requests").
		Select("date_from, date_to, from_date_morning, to_date_morning").
		Where("user_id = ? AND status = 'approved' AND date_from::date <= ?::date AND date_to::date >= ?::date",
			userID, dayStr, dayStr).
		Scan(&rows)

	shape := LeaveNone
	for _, r := range rows {
		isStart := r.DateFrom.Format("2006-01-02") == dayStr
		isEnd := r.DateTo.Format("2006-01-02") == dayStr

		switch {
		case isStart && isEnd:
			// ใบวันเดียว — ครึ่งเช้า / ครึ่งบ่าย / เต็มวัน
			switch {
			case !r.FromDateMorning:
				// เริ่มลาตอนบ่าย = ทำงานเช้า
				if shape == LeaveNone {
					shape = LeaveAfternoon
				} else {
					shape = LeaveFullDay // มีใบอื่นทับอีกครึ่ง
				}
			case r.ToDateMorning:
				// ลาจบตอนเที่ยง = ทำงานบ่าย
				if shape == LeaveNone {
					shape = LeaveMorning
				} else {
					shape = LeaveFullDay
				}
			default:
				shape = LeaveFullDay
			}
		case isStart && !r.FromDateMorning:
			// วันแรกของใบหลายวัน และเริ่มตอนบ่าย -> เช้ายังทำงาน
			if shape == LeaveNone {
				shape = LeaveAfternoon
			} else {
				shape = LeaveFullDay
			}
		case isEnd && r.ToDateMorning:
			// วันสุดท้ายของใบหลายวัน และจบตอนเที่ยง -> บ่ายยังทำงาน
			if shape == LeaveNone {
				shape = LeaveMorning
			} else {
				shape = LeaveFullDay
			}
		default:
			shape = LeaveFullDay
		}

		if shape == LeaveFullDay {
			break
		}
	}
	return shape
}

// isCompanyHoliday บอกว่าวันนั้นเป็นวันหยุดขององค์กรมั้ย
// (ข้าม is_working_day = true เช่นวันแรงงานที่องค์กรทำงานตามปกติ — ดู CheckHoliday)
func isCompanyHoliday(db *gorm.DB, day time.Time) bool {
	var n int64
	db.Table("company_holidays").
		Where("holiday_date = ?::date AND COALESCE(is_working_day, false) = false",
			day.Format("2006-01-02")).
		Count(&n)
	return n > 0
}

// workEndMinutesFor คืนเวลาเลิกงาน (นาทีนับจากเที่ยงคืน) ของวันนั้น
func workEndMinutesFor(cfg AttendanceTimeConfig, shape LeaveShape) int {
	if shape == LeaveAfternoon {
		return cfg.CheckOutLeaveTime.Minutes() // ลาครึ่งบ่าย -> เลิกตอนเที่ยง
	}
	return cfg.CheckOutTime.Minutes()
}

// CheckAttendanceAllowed ตรวจว่าการลงเวลาครั้งนี้ทำได้มั้ย ณ เวลา `at`
//
// คืน nil = ทำได้ / *AttendanceRuleError = ผิดกติกา พร้อมเหตุผลเป็นภาษาไทย
// (เหตุผลถูกส่งกลับไปให้ผู้ใช้เห็น จึงเขียนให้อ่านรู้เรื่อง ไม่ใช่ศัพท์ระบบ)
func CheckAttendanceAllowed(db *gorm.DB, userID string, kind string, at time.Time,
	hasCheckIn bool, hasCheckOut bool) error {

	return decideAttendance(
		ReadAttendanceTimeConfig(db),
		leaveShapeOf(db, userID, at),
		at.Weekday() == time.Saturday || at.Weekday() == time.Sunday,
		isCompanyHoliday(db, at),
		kind,
		at.Hour()*60+at.Minute(),
		hasCheckIn, hasCheckOut,
	)
}

// decideAttendance คือตัวตัดสินล้วนๆ — ไม่แตะฐานข้อมูล ไม่ดูนาฬิกา
// แยกออกมาเพื่อให้เทสครบทุกเคส (สถานะลา x ช่วงเวลา x การกระทำ) ได้โดยไม่ต้องมี DB
func decideAttendance(cfg AttendanceTimeConfig, shape LeaveShape,
	isWeekend bool, isHoliday bool, kind string, nowMin int,
	hasCheckIn bool, hasCheckOut bool) error {

	// 1. วันที่ทำงานไม่ได้เลย
	if isWeekend {
		return &AttendanceRuleError{Reason: "วันหยุดสุดสัปดาห์ ลงเวลาไม่ได้"}
	}
	if isHoliday {
		return &AttendanceRuleError{Reason: "วันหยุดขององค์กร ลงเวลาไม่ได้"}
	}
	if shape == LeaveFullDay {
		return &AttendanceRuleError{Reason: "วันนี้คุณลางานทั้งวัน ลงเวลาไม่ได้"}
	}

	endMin := workEndMinutesFor(cfg, shape)
	endStr := fmt.Sprintf("%02d:%02d", endMin/60, endMin%60)

	switch kind {
	case "CHECK_IN":
		if hasCheckIn {
			return &AttendanceRuleError{Reason: "วันนี้คุณเช็คอินไปแล้ว"}
		}
		// เช็คอินได้ตลอดจนถึงเวลาเลิกงาน — รวมถึงก่อนเวลาเข้างานด้วย
		// (มาก่อนเวลาไม่ใช่ความผิด ส่วนมาสายหรือไม่คิดจากเวลาเข้างานตอนทำสถิติ)
		if nowMin >= endMin {
			return &AttendanceRuleError{
				Reason: fmt.Sprintf("เลยเวลาเลิกงาน (%s) แล้ว เช็คอินไม่ได้", endStr)}
		}
		return nil

	case "CHECK_OUT":
		if !hasCheckIn {
			return &AttendanceRuleError{Reason: "ยังไม่ได้เช็คอิน จึงเช็คเอาท์ไม่ได้"}
		}
		if hasCheckOut {
			return &AttendanceRuleError{Reason: "วันนี้คุณเช็คเอาท์ไปแล้ว"}
		}
		if nowMin < endMin {
			return &AttendanceRuleError{
				Reason: fmt.Sprintf("ยังไม่ถึงเวลาเลิกงาน (%s) เช็คเอาท์ไม่ได้", endStr)}
		}
		return nil
	}

	return &AttendanceRuleError{Reason: "ประเภทการลงเวลาไม่ถูกต้อง"}
}

// --- ลายเซ็นผู้อนุมัติ -------------------------------------------------------

// 🚩 (2026-09-01) `approve-need-signature` เคยถูกเช็คแค่ในแอป — ยิง API ตรงโดย
// ไม่แนบลายเซ็นก็อนุมัติผ่าน รูปแบบเดียวกับ `request-need-signature` ที่ปิดช่อง
// ไปแล้วตอนสร้างคำขอ สองฟังก์ชันนี้ให้ handler ฝั่งอนุมัติเรียกใช้

// ApproveSignatureRequiredForAttendance บอกว่าคำขอแก้เวลาต้องมีลายเซ็นผู้อนุมัติมั้ย
// อ่านไม่ได้ = ไม่บังคับ (แนวเดียวกับจุดอื่นในระบบ ที่ไม่ทำให้ทั้ง endpoint พังเพราะ config)
func (r *AttendanceApprovalRepo) ApproveSignatureRequired() bool {
	var raw string
	if err := r.db.Table("system_configs").
		Select("config_value").
		Where("config_key = ?", "attendance_request").
		Scan(&raw).Error; err != nil || raw == "" {
		return false
	}

	var cfg struct {
		ApproveNeedSignature bool `json:"approve-need-signature"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return false
	}
	return cfg.ApproveNeedSignature
}

// ApproveSignatureRequired บอกว่าใบลาใบนี้ต้องมีลายเซ็นผู้อนุมัติมั้ย
// leave_config แยกค่าตามประเภทการลา (sick / personal / vacation / ...) จึงต้องรู้
// ประเภทของใบก่อน — รับ reqID มาแล้วไปหาเองเพื่อให้ handler เรียกง่าย
func (r *LeaveApprovalRepo) ApproveSignatureRequired(reqID int) bool {
	var leaveType string
	if err := r.db.Table("leave_requests").
		Select("leave_type").
		Where("id = ?", reqID).
		Scan(&leaveType).Error; err != nil || leaveType == "" {
		return false
	}

	var raw string
	if err := r.db.Table("system_configs").
		Select("config_value").
		Where("config_key = ?", "leave_config").
		Scan(&raw).Error; err != nil || raw == "" {
		return false
	}

	var byType map[string]struct {
		ApproveNeedSignature bool `json:"approve-need-signature"`
	}
	if err := json.Unmarshal([]byte(raw), &byType); err != nil {
		return false
	}
	return byType[leaveType].ApproveNeedSignature
}

// --- สิทธิ์ "ดูข้อมูลบุคลากร" -------------------------------------------------

// 🚩 (2026-09-02) เดิม `checkPermission` ถูกก๊อปไว้เหมือนกันเป๊ะ 3 ที่
// (PersonnelRepo / LeaveApprovalRepo / AttendanceApprovalRepo) และไม่มีที่ไหน
// นับ HR เลย -> ฝ่ายบุคคลเปิดข้อมูลของคนที่ไม่ใช่ลูกน้องตัวเองไม่ได้
// รวมเป็นตัวเดียวตรงนี้ เติมนโยบายทีเดียวมีผลครบทุกเส้น
//
// **สิทธิ์ "ดู" กับ "อนุมัติ" แยกกัน** (ดู CLAUDE.md ข้อ 7) — ตัวนี้คือฝั่งดูอย่างเดียว
// HR ดูได้ทุกคนแต่ **อนุมัติไม่ได้** เพราะ `canApprove` / `CheckApprovalPermission`
// ยังจำกัด admin กับ role_type=main เหมือนเดิม ไม่ได้แตะ

// HasAdminOrHRRole บอกว่า user คนนี้ถือ role_type admin หรือ hr อยู่มั้ย
func HasAdminOrHRRole(db *gorm.DB, userID string) bool {
	var n int64
	db.Table("user_roles ur").
		Joins("JOIN role r ON ur.role_id = r.role_id").
		Where("ur.user_id = ? AND r.role_type IN ?", userID, []string{"admin", "hr"}).
		Count(&n)
	return n > 0
}

// CanViewPersonnel เช็คสิทธิ์ "ดูข้อมูล" ของบุคลากรรายหนึ่ง
//
//	ตัวเอง                                    -> ได้
//	admin / hr                                -> ได้ทุกคน
//	หัวหน้าที่ผูกไว้ใน subordinate_manager_roles -> ได้เฉพาะลูกน้องตัวเอง
//	                                             (role_type ไหนก็ได้ ไม่จำกัดแค่ main)
func CanViewPersonnel(db *gorm.DB, viewerID, targetID string) bool {
	if viewerID == targetID {
		return true
	}
	if HasAdminOrHRRole(db, viewerID) {
		return true
	}

	var n int64
	db.Table("subordinate_manager_roles smr").
		Joins("JOIN user_roles mr ON smr.manager_role_id = mr.role_id").
		Where("mr.user_id = ? AND smr.subordinate_id = ?", viewerID, targetID).
		Count(&n)
	return n > 0
}
