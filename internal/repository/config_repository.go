package repository

import (
	"encoding/json"
	"errors"
	"fmt"
	"my-app/internal/entity"
	"strings"
	"time"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ConfigRepo struct {
	db *gorm.DB
}

func NewConfigRepo(db *gorm.DB) *ConfigRepo {
	return &ConfigRepo{db: db}
}

// DB เปิดให้ handler อ่านตารางประกอบได้ (เช่น รายชื่อประเภทการลา) โดยไม่ต้อง
// ผูก repo อีกตัวเข้ามาเพียงเพื่อ query เดียว
func (r *ConfigRepo) DB() *gorm.DB { return r.db }

// SaveConfig บันทึกหรืออัปเดตค่า Config (Upsert)
func (r *ConfigRepo) SaveConfig(key string, value interface{}) error {
	// 1. แปลง Struct เป็น Map (JSON)
	jsonBytes, _ := json.Marshal(value)
	var jsonMap map[string]interface{}
	json.Unmarshal(jsonBytes, &jsonMap)

	config := entity.SystemConfig{
		ConfigKey:   key,
		ConfigValue: jsonMap,
	}

	// 2. Upsert: ถ้า Key ซ้ำ ให้ Update Value
	return r.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "config_key"}},
		DoUpdates: clause.AssignmentColumns([]string{"config_value", "updated_at"}),
	}).Create(&config).Error
}

// SaveBudgetYearWithMode บันทึก config วันตัดรอบ + ปรับขอบเขตปีงบ ใน transaction เดียว
//
// 🚩 ต้องอยู่ใน transaction เดียวกัน (2026-08-13): ถ้าปรับขอบเขตไม่ผ่าน (เช่นติดคำขอลาที่
// จะกลายเป็นคร่อมปีงบ) ต้อง rollback การบันทึก config ด้วย ไม่งั้น config จะถูกเปลี่ยนไป
// แล้วแต่ขอบเขตปีงบยังเป็นของเดิม = สถานะไม่ตรงกัน
func (r *ConfigRepo) SaveBudgetYearWithMode(value interface{}, mode string) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		jsonBytes, _ := json.Marshal(value)
		var jsonMap map[string]interface{}
		if err := json.Unmarshal(jsonBytes, &jsonMap); err != nil {
			return err
		}

		config := entity.SystemConfig{ConfigKey: "budget_year", ConfigValue: jsonMap}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "config_key"}},
			DoUpdates: clause.AssignmentColumns([]string{"config_value", "updated_at"}),
		}).Create(&config).Error; err != nil {
			return err
		}

		return ApplyBudgetYearChange(tx, mode)
	})
}

// GetCurrentBudgetPeriod ให้ handler เรียกผ่าน repo ได้
func (r *ConfigRepo) GetCurrentBudgetPeriod() (int, time.Time, time.Time, error) {
	return GetCurrentBudgetPeriod(r.db)
}

// GetConfig ดึงค่า Config ตาม Key
func (r *ConfigRepo) GetConfig(key string) (map[string]interface{}, error) {
	var config entity.SystemConfig
	// ค้นหาตาม Key
	err := r.db.First(&config, "config_key = ?", key).Error
	if err != nil {
		return nil, err
	}
	return config.ConfigValue, nil
}


type BudgetConfig struct {
	Day   int `json:"day"`
	Month int `json:"month"`
}

// readBudgetConfig อ่าน config "วันตัดรอบปีงบประมาณ" ปัจจุบัน (default 1 ม.ค. ถ้าไม่มี/พัง)
func readBudgetConfig(db *gorm.DB) BudgetConfig {
	def := BudgetConfig{Day: 1, Month: 1}

	var configValue string
	err := db.Table("system_configs").
		Select("config_value").
		Where("config_key = ?", "budget_year").
		Scan(&configValue).Error
	if err != nil || configValue == "" {
		return def
	}

	var c BudgetConfig
	if err := json.Unmarshal([]byte(configValue), &c); err != nil {
		return def
	}
	if c.Month < 1 || c.Month > 12 || c.Day < 1 || c.Day > 31 {
		return def
	}
	return c
}

// dayOnly ตัดเวลาทิ้ง เหลือแต่วันที่ (กันปัญหา timezone ตอนเทียบกับคอลัมน์ date)
func dayOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func dstr(t time.Time) string { return t.Format("2006-01-02") }

// nextCutoffAfter หาวันตัดรอบครั้งถัดไปที่อยู่ "หลัง" after จริงๆ
func nextCutoffAfter(after time.Time, cfg BudgetConfig) time.Time {
	cut := time.Date(after.Year(), time.Month(cfg.Month), cfg.Day, 0, 0, 0, 0, time.UTC)
	for !cut.After(after) {
		cut = cut.AddDate(1, 0, 0)
	}
	return cut
}

// periodAfter คำนวณช่วงปีงบถัดไป โดยเริ่มต่อจาก prevEnd ทันที (ห้ามมีช่องว่าง)
// ถ้าช่วงที่ได้สั้นกว่า 6 เดือน (เกิดตอนย้ายวันตัดรอบไปใกล้ปลายรอบเดิม) จะยืดไปอีกรอบ
// เพื่อไม่ให้เกิดปีงบสั้นผิดปกติ/เลขปีชนกับปีก่อนหน้า
func periodAfter(prevEnd time.Time, cfg BudgetConfig) (int, time.Time, time.Time) {
	start := prevEnd.AddDate(0, 0, 1)
	cut := nextCutoffAfter(start, cfg)
	if cut.Before(start.AddDate(0, 6, 0)) {
		cut = cut.AddDate(1, 0, 0)
	}
	end := cut.AddDate(0, 0, -1)
	return end.Year(), start, end // เลขปีงบ = ปีปฏิทินที่รอบนั้น "สิ้นสุด" (ตามธรรมเนียมไทย)
}

// seedPeriod สร้างช่วงแรกสุดที่ครอบ d (ใช้ตอน budget_years ยังว่างเปล่า)
func seedPeriod(d time.Time, cfg BudgetConfig) (int, time.Time, time.Time) {
	cut := nextCutoffAfter(d, cfg)
	end := cut.AddDate(0, 0, -1)
	start := cut.AddDate(-1, 0, 0)
	return end.Year(), start, end
}

// savePeriod บันทึกช่วงปีงบ — ถ้าเลขปีชนของเดิมที่เป็นคนละช่วง ให้ขยับเลขปีไป
func savePeriod(db *gorm.DB, year int, start, end time.Time) (int, error) {
	for i := 0; i < 5; i++ {
		var existing struct {
			Start *time.Time `gorm:"column:date_start"`
			End   *time.Time `gorm:"column:date_end"`
		}
		if err := db.Table("budget_years").Select("date_start, date_end").
			Where("year = ?", year).Scan(&existing).Error; err != nil {
			return 0, err
		}
		if existing.End == nil {
			break // เลขปีนี้ยังว่าง ใช้ได้เลย
		}
		if dayOnly(*existing.Start).Equal(start) && dayOnly(*existing.End).Equal(end) {
			return year, nil // มีอยู่แล้วและตรงกันเป๊ะ
		}
		year++
	}

	err := db.Exec(`
		INSERT INTO budget_years (year, date_start, date_end)
		VALUES (?, ?::date, ?::date)
		ON CONFLICT (year) DO NOTHING
	`, year, dstr(start), dstr(end)).Error
	return year, err
}

// GetBudgetYear คืนเลขปีงบประมาณของวันที่ที่ระบุ
//
// 🚩 แก้ (2026-08-13): เดิมคำนวณสดจาก config ทุกครั้ง — พอ admin แก้วันตัดรอบ วันที่ใน
// อดีตทั้งหมดจะถูกตีความปีงบใหม่ย้อนหลัง ไม่ตรงกับ leave_balances/leave_requests ที่
// บันทึกไว้แล้ว ตอนนี้เปลี่ยนเป็น lookup จากตาราง budget_years ที่เก็บขอบเขตจริงไว้
// (ช่วงที่สร้างแล้ว = แช่แข็ง) ถ้ายังไม่มีช่วงที่ครอบวันนั้นค่อยสร้างเพิ่มตาม config ปัจจุบัน
func GetBudgetYear(db *gorm.DB, targetDate time.Time) (int, error) {
	d := dayOnly(targetDate)

	var year int
	if err := db.Table("budget_years").Select("year").
		Where("?::date BETWEEN date_start AND date_end", dstr(d)).
		Scan(&year).Error; err != nil {
		return d.Year(), err
	}
	if year != 0 {
		return year, nil
	}

	return materializeFor(db, d)
}

// GetCurrentBudgetPeriod คืนเลขปีงบ + ขอบเขต (วันเริ่ม/วันจบ) ของปีงบที่ครอบ "วันนี้"
func GetCurrentBudgetPeriod(db *gorm.DB) (int, time.Time, time.Time, error) {
	today := dayOnly(time.Now())

	year, err := GetBudgetYear(db, today) // materialize ให้ถ้ายังไม่มี
	if err != nil {
		return 0, time.Time{}, time.Time{}, err
	}

	var p struct {
		Start *time.Time `gorm:"column:date_start"`
		End   *time.Time `gorm:"column:date_end"`
	}
	if err := db.Table("budget_years").Select("date_start, date_end").
		Where("year = ?", year).Scan(&p).Error; err != nil {
		return 0, time.Time{}, time.Time{}, err
	}
	if p.Start == nil || p.End == nil {
		return 0, time.Time{}, time.Time{}, errors.New("ไม่พบขอบเขตปีงบประมาณปัจจุบัน")
	}
	return year, dayOnly(*p.Start), dayOnly(*p.End), nil
}

// materializeFor สร้างช่วงปีงบเพิ่มจนครอบวันที่ d โดยไม่แตะช่วงที่มีอยู่แล้ว
func materializeFor(db *gorm.DB, d time.Time) (int, error) {
	cfg := readBudgetConfig(db)

	var bounds struct {
		MinStart *time.Time `gorm:"column:min_start"`
		MaxEnd   *time.Time `gorm:"column:max_end"`
	}
	if err := db.Table("budget_years").
		Select("MIN(date_start) AS min_start, MAX(date_end) AS max_end").
		Scan(&bounds).Error; err != nil {
		return d.Year(), err
	}

	// ยังไม่มีช่วงไหนเลย -> สร้างช่วงแรกที่ครอบ d
	if bounds.MaxEnd == nil {
		y, s, e := seedPeriod(d, cfg)
		return savePeriod(db, y, s, e)
	}

	// d อยู่หลังช่วงล่าสุด -> เดินหน้าสร้างต่อไปจนครอบ
	if d.After(dayOnly(*bounds.MaxEnd)) {
		prevEnd := dayOnly(*bounds.MaxEnd)
		for i := 0; i < 50; i++ {
			y, s, e := periodAfter(prevEnd, cfg)
			savedYear, err := savePeriod(db, y, s, e)
			if err != nil {
				return d.Year(), err
			}
			if !d.After(e) {
				return savedYear, nil
			}
			prevEnd = e
		}
		return d.Year(), errors.New("ไม่สามารถสร้างช่วงปีงบประมาณให้ครอบวันที่ที่ระบุได้")
	}

	// d อยู่ก่อนช่วงแรกสุด (ข้อมูลเก่ากว่าที่ระบบเคยบันทึก) -> ถอยหลังสร้างย้อนไป
	nextStart := dayOnly(*bounds.MinStart)
	for i := 0; i < 50; i++ {
		end := nextStart.AddDate(0, 0, -1)
		start := end.AddDate(-1, 0, 0).AddDate(0, 0, 1)
		savedYear, err := savePeriod(db, end.Year(), start, end)
		if err != nil {
			return d.Year(), err
		}
		if !d.Before(start) {
			return savedYear, nil
		}
		nextStart = start
	}
	return d.Year(), errors.New("ไม่สามารถสร้างช่วงปีงบประมาณย้อนหลังให้ครอบวันที่ที่ระบุได้")
}

// ApplyBudgetYearChange ปรับขอบเขตปีงบหลัง admin แก้ "วันตัดรอบ" ใน config
//
//	mode = "next"    -> ไม่แตะปีงบปัจจุบันเลย วันตัดรอบใหม่จะเริ่มมีผลกับปีงบถัดไป (ปลอดภัยสุด)
//	mode = "current" -> ปิดปีงบปัจจุบันที่วันตัดรอบใหม่ครั้งถัดไปทันที (ปีนั้นจะสั้น/ยาวกว่า 12 เดือน)
//
// ไม่ว่าโหมดไหน ช่วงปีงบที่ผ่านไปแล้วจะไม่ถูกแตะต้องเสมอ
func ApplyBudgetYearChange(db *gorm.DB, mode string) error {
	today := dayOnly(time.Now())

	// ให้แน่ใจว่ามีช่วงที่ครอบ "วันนี้" อยู่ก่อน
	if _, err := GetBudgetYear(db, today); err != nil {
		return err
	}
	if mode != "current" {
		return nil // "next": ของเดิมไม่ต้องแตะ ปีถัดไปจะถูกสร้างตาม config ใหม่เอง
	}

	cfg := readBudgetConfig(db)

	var cur struct {
		Year int        `gorm:"column:year"`
		End  *time.Time `gorm:"column:date_end"`
	}
	if err := db.Table("budget_years").Select("year, date_end").
		Where("?::date BETWEEN date_start AND date_end", dstr(today)).
		Scan(&cur).Error; err != nil {
		return err
	}
	if cur.Year == 0 || cur.End == nil {
		return nil
	}

	newEnd := nextCutoffAfter(today, cfg).AddDate(0, 0, -1)
	curEnd := dayOnly(*cur.End)
	if newEnd.Equal(curEnd) {
		return nil // วันตัดรอบใหม่ให้ผลเท่าเดิม ไม่ต้องทำอะไร
	}

	// 🚩 (2026-08-13) ห้าม "ย่น" ปีงบปัจจุบันเด็ดขาด — ถ้าวันตัดรอบใหม่จะทำให้ปีปัจจุบันจบ
	// เร็วกว่าเดิม ให้ทำตัวเหมือน mode=next แทน (ไม่แตะปีปัจจุบัน ปล่อยให้ปีถัดไปใช้ค่าใหม่
	// ซึ่งจะยาว ~12 เดือนพอดี) เหตุผล:
	//  1. การย่นทำให้คำขอลาที่ยื่นถูกต้องไว้แล้ว กลายเป็นคร่อมปีงบ/หลุดออกนอกปีงบทันที
	//  2. ถ้าย่นเยอะๆ อาจตัดจบปีงบ "วันนี้" เลย → ขึ้นปีงบใหม่ที่ยังไม่มีโควตา ทำให้
	//     อนุมัติลาไม่ได้ทั้งองค์กรจนกว่า HR จะตั้งโควตาใหม่
	// (ขยายให้ยาวขึ้นยังทำได้ปกติ เพราะช่วงเดิมเป็น subset ของช่วงใหม่ ไม่กระทบใคร)
	if newEnd.Before(curEnd) {
		return nil
	}

	// ลบเฉพาะช่วง "อนาคต" ที่ยังไม่มีข้อมูลผูกอยู่ แล้วปล่อยให้สร้างใหม่ตาม config ใหม่
	// (กันเผลอลบปีที่ตั้งโควตา/มีคำขอลาไว้แล้ว)
	if err := db.Exec(`
		DELETE FROM budget_years
		WHERE date_start > ?::date
		  AND year NOT IN (SELECT DISTINCT year FROM leave_balances WHERE year IS NOT NULL)
		  AND year NOT IN (SELECT DISTINCT budget_year FROM leave_requests WHERE budget_year IS NOT NULL)
	`, dstr(dayOnly(*cur.End))).Error; err != nil {
		return err
	}

	// ถ้ายังมีช่วงอนาคตเหลืออยู่ (ลบไม่ได้เพราะมีข้อมูลผูก) ห้ามยืดปีปัจจุบันทับมัน
	// — ตัดให้จบก่อนช่วงนั้นเริ่มพอดี ไม่งั้นจะเกิดช่วงซ้อนทับกัน
	var nextRow struct {
		NextStart *time.Time `gorm:"column:next_start"`
	}
	if err := db.Table("budget_years").Select("MIN(date_start) AS next_start").
		Where("date_start > ?::date", dstr(dayOnly(*cur.End))).
		Scan(&nextRow).Error; err != nil {
		return err
	}
	if nextRow.NextStart != nil {
		limit := dayOnly(*nextRow.NextStart).AddDate(0, 0, -1)
		if newEnd.After(limit) {
			newEnd = limit
		}
	}

	// อย่าย่นปีปัจจุบันจนจบก่อนวันนี้ (จะทำให้วันนี้ไม่มีปีงบครอบ)
	if newEnd.Before(today) {
		return nil
	}

	// 🚩 safety net: คำขอลาที่ยื่นถูกต้องไว้ก่อนหน้า ต้องไม่กลายเป็น "คร่อม" ปีงบหลังแก้
	// ตอนนี้เข้าเงื่อนไขนี้ไม่ได้แล้วจากทางปกติ (เพราะห้ามย่นไปด้านบน — ขยายอย่างเดียว
	// ไม่มีทางทำให้คำขอเดิมหลุดออกนอกช่วง) แต่คงไว้กันพลาดถ้าภายหลังมีการเปิดให้ย่นอีก
	var pending []struct {
		ID   int       `gorm:"column:id"`
		From time.Time `gorm:"column:date_from"`
		To   time.Time `gorm:"column:date_to"`
	}
	if err := db.Table("leave_requests").
		Select("id, date_from, date_to").
		Where("status = ? AND budget_year = ?", "pending", cur.Year).
		Find(&pending).Error; err != nil {
		return err
	}

	var blocking []string
	for _, r := range pending {
		if dayOnly(r.To).After(newEnd) {
			blocking = append(blocking, fmt.Sprintf("LEV%012d", r.ID))
		}
	}
	if len(blocking) > 0 {
		return fmt.Errorf(
			"ไม่สามารถปิดรอบปีงบประมาณที่วันดังกล่าวได้ เนื่องจากมีคำขอลาที่รออนุมัติอยู่คร่อมวันตัดรอบใหม่ (%s) กรุณาอนุมัติ/ปฏิเสธคำขอเหล่านี้ก่อน หรือเลือกให้มีผลปีงบประมาณถัดไปแทน",
			strings.Join(blocking, ", "),
		)
	}

	return db.Table("budget_years").Where("year = ?", cur.Year).
		Update("date_end", dstr(newEnd)).Error
}
// --- attendance_time: ตัวอ่านกลาง ------------------------------------------

// AttendanceTimeConfig คือค่าเวลาทำงานที่ admin ตั้งได้ในหน้า "ตั้งค่าการลงชื่อเข้า-ออกงาน"
//
// 🚩 (2026-09-01) เพิ่มตัวนี้เพราะเดิม**ไม่มีตัวอ่านกลาง** ใครอยากใช้ก็ไปอ่าน
// system_configs เองบ้าง หรือฝังตัวเลขไว้ตรงๆ บ้าง ผลคือแก้ config แล้วพฤติกรรม
// เปลี่ยนไม่ครบ — บางหน้าใช้ค่าใหม่ บางหน้ายังใช้ค่าที่ฝังไว้ เช่น
//   - personnel_repo นับขาดงานด้วยเลข 16 ที่ฝังไว้ ทั้งที่ไฟล์เดียวกันอ่าน config
//     มาใช้กับ "เวลาเข้างาน" อยู่แล้ว
//   - user_handler จำแนกลาครึ่งวันด้วยเลข 12/13 ที่ฝังไว้ ทั้งที่ config มี
//     check-out-leave-time / check-in-leave-time ให้ตั้งอยู่แล้ว
type AttendanceTimeConfig struct {
	CutoffTime        TimePairValue `json:"cutoff-time"`
	CheckInTime       TimePairValue `json:"check-in-time"`
	CheckOutTime      TimePairValue `json:"check-out-time"`
	CheckInLeaveTime  TimePairValue `json:"check-in-leave-time"`
	CheckOutLeaveTime TimePairValue `json:"check-out-leave-time"`
	AutoCheckout      bool          `json:"auto-checkout"`
}

// TimePairValue เก็บเวลาแบบ ชั่วโมง/นาที ตามรูปแบบที่เก็บใน system_configs
type TimePairValue struct {
	Hour   int `json:"hour"`
	Minute int `json:"minute"`
}

// Minutes คืนเวลาเป็นนาทีนับจากเที่ยงคืน — ใช้เทียบเวลาให้ครบทั้งชั่วโมงและนาที
// (เทียบแค่ `.Hour` เป็นบั๊กที่เคยเจอมาแล้วทั้งใน validation และในตรรกะนับขาดงาน)
func (t TimePairValue) Minutes() int { return t.Hour*60 + t.Minute }

// defaultAttendanceTime คือค่าที่ใช้เมื่อยังไม่เคยตั้ง config หรืออ่าน/แปลงไม่ผ่าน
// ตรงกับค่า default ใน handler (GetAttendanceTime) เพื่อไม่ให้สองที่ตอบไม่ตรงกัน
func defaultAttendanceTime() AttendanceTimeConfig {
	return AttendanceTimeConfig{
		CutoffTime:        TimePairValue{Hour: 0, Minute: 0},
		CheckInTime:       TimePairValue{Hour: 8, Minute: 30},
		CheckOutTime:      TimePairValue{Hour: 16, Minute: 30},
		CheckInLeaveTime:  TimePairValue{Hour: 13, Minute: 0},
		CheckOutLeaveTime: TimePairValue{Hour: 12, Minute: 0},
	}
}

// ReadAttendanceTimeConfig อ่าน config เวลาทำงาน — คืนค่า default เมื่ออ่านไม่ได้
// ไม่คืน error เพราะทุกจุดที่เรียกใช้ต้องเดินต่อได้เสมอ (เป็นค่าประกอบการคำนวณ
// ไม่ใช่ข้อมูลหลัก) การล้มเหลวเงียบๆ ตรงนี้ปลอดภัยกว่าการทำทั้ง endpoint พัง
func ReadAttendanceTimeConfig(db *gorm.DB) AttendanceTimeConfig {
	cfg := defaultAttendanceTime()

	var raw string
	if err := db.Table("system_configs").
		Select("config_value").
		Where("config_key = ?", "attendance_time").
		Scan(&raw).Error; err != nil || raw == "" {
		return cfg
	}

	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return defaultAttendanceTime()
	}
	return cfg
}

// AttendanceTimeConfig ให้ handler ที่ถือ UserRepo อยู่เรียกใช้ได้โดยไม่ต้องรู้จัก db
func (r *UserRepo) AttendanceTimeConfig() AttendanceTimeConfig {
	return ReadAttendanceTimeConfig(r.db)
}
