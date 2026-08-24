package repository

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"gorm.io/gorm"
)

// 1. สร้าง Struct สำหรับ HolidayRepo โดยเฉพาะ
type HolidayRepo struct {
	db *gorm.DB
}

func NewHolidayRepo(db *gorm.DB) *HolidayRepo {
	return &HolidayRepo{db: db}
}

// 2. Struct รับข้อมูลจาก BOT API
type BOTHolidayResponse struct {
	Result struct {
		Data []struct {
			Date                   string `json:"Date"`
			HolidayDescriptionThai string `json:"HolidayDescriptionThai"`
		} `json:"data"`
	} `json:"result"`
}

type HolidayData struct {
	Date        time.Time
	Description string
	Year        int
}

// 3. ฟังก์ชันบันทึกข้อมูลลง DB
func (r *HolidayRepo) SyncHolidays(holidays []HolidayData) error {
	for _, h := range holidays {
		// 🚩 แก้: ON CONFLICT DO UPDATE แทน DO NOTHING — ถ้า BOT แก้ description/year ของวันหยุดที่เคย sync
		// ไปแล้ว ให้อัปเดตตาม (เดิมค้างค่าเก่าตลอดไปเงียบๆ). ไม่ลบแถวที่ BOT ยกเลิกออกอัตโนมัติ (เสี่ยงเกินไป
		// เพราะแยกไม่ออกว่าแถวไหนมาจาก BOT จริงๆ vs แอดมินเพิ่มเอง — ต้องลบด้วยมือถ้าจำเป็น)
		// 🚩 (2026-08-22) is_working_day: BOT API เป็น "วันหยุดสถาบันการเงิน" ซึ่งมีบางวัน
		// ที่องค์กรเราทำงานตามปกติ (เช่น วันแรงงานแห่งชาติ ธนาคารหยุดแต่เราไม่หยุด)
		// ตั้งค่าเริ่มต้นจาก description ตอน insert แต่ ON CONFLICT จะไม่ทับค่าเดิม
		// เพื่อให้แอดมินแก้เองแล้วการ sync รอบถัดไปไม่ล้างทิ้ง
		sql := `
			INSERT INTO company_holidays (holiday_date, description, year, is_working_day)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (holiday_date) DO UPDATE SET description = EXCLUDED.description, year = EXCLUDED.year
		`
		isWorkingDay := h.Description == "วันแรงงานแห่งชาติ"
		if err := r.db.Exec(sql, h.Date, h.Description, h.Year, isWorkingDay).Error; err != nil {
			log.Println("Error inserting holiday:", err)
		}
	}
	return nil
}

// 4. ฟังก์ชันหลักสำหรับดึง API และบันทึก
func (r *HolidayRepo) FetchAndSyncHolidays() error {
	log.Println("[CRON] กำลังดึงข้อมูลวันหยุดจาก BOT API...")

	url := "https://gateway.api.bot.or.th/financial-institutions-holidays/"
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Add("Accept", "application/json")

	// 🔑 อ่านจาก env แทนการ hardcode ในซอร์ส (ตั้งค่าใน .env: BOT_API_TOKEN)
	botToken := os.Getenv("BOT_API_TOKEN")
	if botToken == "" {
		log.Println("[CRON] ข้าม sync วันหยุด: ไม่ได้ตั้งค่า BOT_API_TOKEN ใน env")
		return errors.New("BOT_API_TOKEN is not set")
	}
	req.Header.Add("Authorization", botToken)

	client := &http.Client{Timeout: 10 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		log.Println("[CRON] ดึงข้อมูลไม่สำเร็จ:", err)
		return err
	}
	defer res.Body.Close()

	body, _ := io.ReadAll(res.Body)
	var botRes BOTHolidayResponse
	if err := json.Unmarshal(body, &botRes); err != nil {
		log.Println("[CRON] แปลง JSON ไม่สำเร็จ:", err)
		return err
	}

	var holidaysToSave []HolidayData
	for _, item := range botRes.Result.Data {
		parsedDate, err := time.Parse("2006-01-02", item.Date)
		if err != nil {
			continue 
		}
		holidaysToSave = append(holidaysToSave, HolidayData{
			Date:        parsedDate,
			Description: item.HolidayDescriptionThai,
			Year:        parsedDate.Year(),
		})
	}

	// เรียกฟังก์ชันเซฟลง DB
	err = r.SyncHolidays(holidaysToSave)
	if err == nil {
		log.Printf("[CRON] อัปเดตวันหยุดสำเร็จ! จัดการไป %d วัน\n", len(holidaysToSave))
	}
	return err
}