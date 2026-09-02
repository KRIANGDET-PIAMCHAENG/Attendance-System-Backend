package repository

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	
	"math"
	"strconv"
	"strings"

	"encoding/json"
	"sort"          // 👈 เพิ่มอันนี้

	
)

type PersonnelRepo struct {
	db *gorm.DB
}

func NewPersonnelRepo(db *gorm.DB) *PersonnelRepo {
	return &PersonnelRepo{db: db}
}

// 🚩 (2026-09-02) ตรรกะย้ายไป `CanViewPersonnel` ใน attendance_rules.go แล้ว
// เดิมฟังก์ชันนี้ถูกก๊อปไว้เหมือนกันเป๊ะอีก 2 ที่ (LeaveApprovalRepo /
// AttendanceApprovalRepo) และไม่มีที่ไหนนับ HR -> ฝ่ายบุคคลดูข้อมูลของคนที่
// ไม่ใช่ลูกน้องตัวเองไม่ได้ รวมเป็นตัวเดียวเพื่อให้แก้นโยบายทีเดียวมีผลครบ
func (r *PersonnelRepo) checkPermission(managerID, targetUserID string) bool {
    return CanViewPersonnel(r.db, managerID, targetUserID)
}
// 1. Get Pending (ใบลาที่รออนุมัติ และ "ยังไม่เลยกำหนดเวลา")
func (r *PersonnelRepo) GetPending(managerID, personnelID string) ([]map[string]interface{}, error) {
	if !r.checkPermission(managerID, personnelID) {
		return nil, errors.New("unauthorized: ไม่มีสิทธิ์ดูข้อมูลของพนักงานท่านนี้")
	}

	// 🌟 ประกาศเป็น Array ว่าง ป้องกันการพ่น null ออกไปให้ Frontend
	results := []map[string]interface{}{}
	type Result struct {
		ID        int
		LeaveType string    `gorm:"column:leave_type"`
		DateFrom  time.Time `gorm:"column:date_from"`
	}
	var rows []Result

	// 🚩 แก้ (2026-09-02) เดิมกรอง `date_from >= now` ดื้อๆ = ใบที่เลยวันลาไปแล้ว
	// และยังไม่มีใครอนุมัติ **หายจากกล่อง "รอดำเนินการ" ทั้งที่ยัง pending อยู่จริง**
	// (ยังโผล่ใน "รายการล่าสุด" ข้างล่างพร้อมไอคอนนาฬิกาทราย จึงดูขัดกันเอง)
	// ใบที่ค้างนานที่สุดคือใบที่ควรได้รับความสนใจที่สุด แต่กลับเป็นใบที่ถูกซ่อน
	//
	// นโยบาย: ใบที่เลยวันลาแล้วถือเป็น **overdue** ไม่ต้องอยู่ในคิว —
	// **ยกเว้นประเภทที่ตั้ง `allow-retroactive` ไว้** (เช่นลาป่วย) ซึ่งลาย้อนหลัง
	// ได้อยู่แล้วโดยออกแบบ จึงต้องอนุมัติได้เสมอไม่ว่าจะเลยวันลาไปนานแค่ไหน
	//
	// เกณฑ์เดียวกับ `IsLeaveOverdue()` ที่หน้าอื่นใช้ — ที่นี่ทำเป็นเงื่อนไขใน SQL
	// เพราะกรองตั้งแต่ต้นทางถูกกว่าดึงมาทั้งหมดแล้วค่อยคัดใน Go
	// ใช้รูปแบบเดียวกับ `leave_repository.go` (มุมมองพนักงาน) และ
	// `leave_approval_repo.go` (หน้าอนุมัติ) ที่เขียนไว้แล้ว จะได้ไม่มีสามแบบ
	// ในระบบเดียวแล้วเพี้ยนกันเงียบๆ เวลาแก้นโยบายทีหลัง
	sql := `SELECT lr.id, lr.leave_type, lr.date_from
            FROM leave_requests lr
            CROSS JOIN (SELECT config_value FROM system_configs WHERE config_key = 'leave_config') sc
            WHERE lr.user_id = ?
              AND lr.status = 'pending'
              AND (
                  CAST(sc.config_value->lr.leave_type->>'allow-retroactive' AS BOOLEAN) = true
                  OR lr.date_from >= CURRENT_TIMESTAMP
              )
            ORDER BY lr.date_from DESC`

	r.db.Raw(sql, personnelID).Scan(&rows)

	for _, row := range rows {
		results = append(results, map[string]interface{}{
			"id":         fmt.Sprintf("LEV%012d", row.ID),
			"leave-type": row.LeaveType,
			"date-start": row.DateFrom.Format(time.RFC3339),
		})
	}
	return results, nil
}

// 2. Get Recent (ประวัติใบลา + ใบลาที่รออนุมัติแต่ "เลยกำหนดเวลาแล้ว")
func (r *PersonnelRepo) GetRecent(managerID, personnelID, startDate, endDate string) ([]map[string]interface{}, error) {
	if !r.checkPermission(managerID, personnelID) {
		return nil, errors.New("unauthorized: ไม่มีสิทธิ์ดูข้อมูลของพนักงานท่านนี้")
	}

	results := []map[string]interface{}{}
	now := time.Now()

	// "รายการล่าสุด" กับ "รอดำเนินการ" ถูกออกแบบให้แบ่งกันคนละครึ่งพอดี ไม่ทับกัน
	//
	// 🚩 แก้ (2026-09-02) พอ `GetPending` รับใบประเภทที่ลาย้อนหลังได้เข้าคิวแล้ว
	// เงื่อนไขเดิมตรงนี้ (`pending AND date_from < now`) ก็ยังกวาดใบเดียวกันมาด้วย
	// ใบเลยโผล่ **ทั้งสองกล่องพร้อมกัน** ต้องตัดเงื่อนไขให้เป็นส่วนเติมเต็มของคิว
	//
	// เหลือในกล่องนี้เฉพาะ: ใบที่ปิดจบแล้ว + ใบที่ค้างจนเกินกำหนดจริงๆ (overdue)
	// = pending ที่เลยวันลาแล้ว **และประเภทนั้นลาย้อนหลังไม่ได้**
	query := r.db.Table("leave_requests lr").
		Select("lr.id, lr.leave_type, lr.date_from, lr.status").
		Joins(`CROSS JOIN (SELECT config_value FROM system_configs WHERE config_key = 'leave_config') sc`).
		Where(`lr.user_id = ? AND (
                  lr.status != 'pending'
                  OR (
                      lr.status = 'pending'
                      AND lr.date_from < ?
                      AND COALESCE(CAST(sc.config_value->lr.leave_type->>'allow-retroactive' AS BOOLEAN), false) = false
                  )
              )`, personnelID, now)

	if startDate != "" && endDate != "" {
		query = query.Where("lr.date_from >= ? AND lr.date_from <= ?", startDate, endDate)
	}

	// 🌟 เรียงจากล่าสุดไปเก่าสุดให้ด้วย เผื่อ Frontend ไม่ได้เรียง
	query = query.Order("lr.date_from DESC")

	type Result struct {
		ID        int
		LeaveType string    `gorm:"column:leave_type"`
		DateFrom  time.Time `gorm:"column:date_from"`
		Status    string    `gorm:"column:status"`
	}
	var rows []Result
	query.Scan(&rows)

	// 🚩 แก้ (2026-08-12): เดิมไม่เช็ค allow-retroactive เลย ทำให้ประเภทลาที่อนุญาตลาย้อนหลังถูกตีตรา
	// "overdue" ผิดๆ ในมุมมองหัวหน้า (ต่างจากมุมมองพนักงานเองที่เช็คถูกต้อง) — ใช้ helper กลางแทน
	retroMap := GetLeaveRetroactiveMap(r.db)

	for _, row := range rows {
		finalStatus := row.Status

		if IsLeaveOverdue(row.Status, row.DateFrom, retroMap[row.LeaveType]) {
			finalStatus = "overdue"
		}

		results = append(results, map[string]interface{}{
			"id":         fmt.Sprintf("LEV%012d", row.ID),
			"leave-type": row.LeaveType,
			"date-start": row.DateFrom.Format(time.RFC3339),
			"status":     finalStatus,
			"approved":   (finalStatus == "approved"),
		})
	}
	return results, nil
}

// 3. Get Filter Range
func (r *PersonnelRepo) GetFilterRange(managerID, personnelID string) (time.Time, time.Time, error) {
	if !r.checkPermission(managerID, personnelID) {
		return time.Time{}, time.Time{}, errors.New("unauthorized: ไม่มีสิทธิ์ดูข้อมูล")
	}

	var res struct {
		Start time.Time `gorm:"column:start_date"`
		End   time.Time `gorm:"column:end_date"`
	}
	err := r.db.Table("leave_requests").
		Select("MIN(date_from) as start_date, MAX(date_to) as end_date").
		Where("user_id = ?", personnelID).
		Scan(&res).Error
	return res.Start, res.End, err
}

// 4. Get Detail (รับ baseURL มาจาก Handler แทนการ Hardcode)
func (r *PersonnelRepo) GetDetail(managerID string, reqID int, baseURL string) (map[string]interface{}, error) {
    // ดึง UserID ของใบคำขอนี้ออกมาก่อน เพื่อเช็คสิทธิ์
    var req struct {
        UserID          string    `gorm:"column:user_id"`
        LeaveType       string    `gorm:"column:leave_type"`
        DateFrom        time.Time `gorm:"column:date_from"`
        DateTo          time.Time `gorm:"column:date_to"`
        FromDateMorning bool      `gorm:"column:from_date_morning"`
        ToDateMorning   bool      `gorm:"column:to_date_morning"`
        Remark          string    `gorm:"column:remark"`
        CreatedAt       time.Time `gorm:"column:created_at"`
        Status          string    `gorm:"column:status"`
    }
    if err := r.db.Table("leave_requests").Where("id = ?", reqID).First(&req).Error; err != nil {
        return nil, errors.New("ไม่พบใบคำขอนี้")
    }

    // 🛡️ เช็คสิทธิ์
    if !r.checkPermission(managerID, req.UserID) {
        return nil, errors.New("unauthorized: คุณไม่มีสิทธิ์ดูรายละเอียดใบคำขอของพนักงานท่านนี้")
    }

    // 🌟 บังคับเป็น Array ว่าง เพื่อไม่ให้ Frontend เจอค่า null กรณีไม่มีไฟล์แนบ
    files := []map[string]interface{}{}
    r.db.Table("leave_attachments").Where("leave_request_id = ?", reqID).
        Select("original_name as \"file-name\", file_path as \"file-url\", file_type as \"file-type\", file_size as \"file-size\"").
        Find(&files)

    // วน Loop เติม Base URL ให้เป็น Link เต็ม
    // ✂️ ลบ baseURL := "http://..." ออก เพราะเรารับมาจาก Parameter แล้ว
    for i := range files {
        if path, ok := files[i]["file-url"].(string); ok && path != "" {
            if !strings.HasPrefix(path, "http") {
                // จัดการเรื่อง / ให้เชื่อมกันได้พอดี ไม่ว่า baseURL จะมี / ปิดท้ายหรือไม่
                cleanBaseURL := strings.TrimRight(baseURL, "/")
                cleanPath := strings.TrimLeft(path, "/")
                
                files[i]["file-url"] = fmt.Sprintf("%s/%s", cleanBaseURL, cleanPath)
            }
        }
    }

    // (ดึงข้อมูลการอนุมัติ)
    var app struct {
        ApproverName string    `gorm:"column:approver_name"`
        ApproveRole  string    `gorm:"column:approve_role"`
        Reason       string    `gorm:"column:reason"`
        CreatedAt    time.Time `gorm:"column:created_at"`
    }
    r.db.Table("leave_approvals").Where("leave_request_id = ?", reqID).First(&app)

    // ถ้ายังไม่มีคนอนุมัติ ให้ไปหาว่า "ตำแหน่งอะไร" ที่ต้องเป็นคนกด Approve (role_type = 'main')
    if app.ApproveRole == "" {
        var expectedRoleName string
        r.db.Table("subordinate_manager_roles smr").
            Select("r.role_name").
            Joins("JOIN role r ON smr.manager_role_id = r.role_id").
            Where("smr.subordinate_id = ? AND r.role_type = ?", req.UserID, "main").
            Limit(1).
            Scan(&expectedRoleName)

        app.ApproveRole = expectedRoleName
    }

    // 🚩 แก้ (2026-08-12): เดิมไม่เช็ค allow-retroactive เลย — ใช้ helper กลางแทน (ดู GetRecent ด้านบน)
    finalStatus := req.Status
    retroMap := GetLeaveRetroactiveMap(r.db)
    if IsLeaveOverdue(req.Status, req.DateFrom, retroMap[req.LeaveType]) {
        finalStatus = "overdue" // เปลี่ยนสถานะเป็นเลยกำหนด ถ้าถึงวันลาแล้วยังไม่มีใครอนุมัติ และ leave type นี้ไม่อนุญาตย้อนหลัง
    }

    // 🌟 ดักค่า 0001-01-01 ถ้ายังไม่มีประวัติการอนุมัติ ให้ส่งกลับเป็น null
    var approveDateStr interface{} = nil
    if !app.CreatedAt.IsZero() {
        approveDateStr = app.CreatedAt.Format(time.RFC3339)
    }

    // ประกอบร่าง JSON ส่งกลับ
    return map[string]interface{}{
        "request-detail": map[string]interface{}{
            "leave-type":        req.LeaveType,
            "date-from":         req.DateFrom.Format(time.RFC3339),
            "date-to":           req.DateTo.Format(time.RFC3339),
            "from-date-morning": req.FromDateMorning,
            "to-date-morning":   req.ToDateMorning,
            "remark":            req.Remark,
            "evidence-files":    files,
            "request-date":      req.CreatedAt.Format(time.RFC3339),
        },
        "approve-detail": map[string]interface{}{
            "status":       finalStatus,     // 👈 ยัดค่า overdue หรือสถานะจริงกลับไป
            "approve-role": app.ApproveRole,
            "approver":     app.ApproverName,
            "reason":       app.Reason,
            "approve-date": approveDateStr,  // 👈 จะกลายเป็น null ใน JSON ถ้ายังไม่มีคนอนุมัติ
        },
    }, nil
}

// 5. Get Users (หัวหน้าเห็นเฉพาะลูกน้อง หรือ Admin เห็นทุกคน)
func (r *PersonnelRepo) GetUsers(managerID string) ([]map[string]interface{}, error) {
    // 🚩 (2026-09-02) เดิมเช็คแค่ admin -> HR เปิดหน้าข้อมูลบุคลากรแล้วเห็นเฉพาะ
    // คนที่ตัวเองถูกผูกเป็นหัวหน้าไว้ ซึ่งฝ่ายบุคคลส่วนใหญ่ไม่ได้ถูกผูกกับใครเลย
    // จึงเห็นรายชื่อว่างเปล่า ตอนนี้ HR เห็นครบทุกคนเหมือน admin
    // (เห็นได้ ≠ อนุมัติได้ — canApprove ยังจำกัด admin/main เหมือนเดิม)
    seesEveryone := HasAdminOrHRRole(r.db, managerID)

    query := r.db.Table("user_info ui").
        Select("ui.user_id, ui.fullname_thai, ui.fullname_eng, ui.picture, ui.role_init, r.role_id, r.role_name, r.role_color").
        Joins("LEFT JOIN user_roles ur ON ui.user_id = ur.user_id").
        Joins("LEFT JOIN role r ON ur.role_id = r.role_id")

    // 🛡️ คนที่ไม่ใช่ admin/hr ให้ Filter เอามาแค่ "ลูกน้อง"
    if !seesEveryone {
        // 🌟 [แก้ตรงนี้] ดึง subordinate_id ตรงๆ จากตาราง subordinate_manager_roles ไม่ต้องไป JOIN user_roles ฝั่งลูกน้องแล้ว
        subQuery := r.db.Table("subordinate_manager_roles smr").
            Select("smr.subordinate_id").
            Joins("JOIN user_roles mr ON smr.manager_role_id = mr.role_id").
            Where("mr.user_id = ?", managerID)
        
        query = query.Where("ui.user_id IN (?)", subQuery)
    }

    type UserRow struct {
        ID string `gorm:"column:user_id"`; NameTh string `gorm:"column:fullname_thai"`; NameEn string `gorm:"column:fullname_eng"`
        Pic string `gorm:"column:picture"`; InitRole string `gorm:"column:role_init"`; RoleID string; RoleName string; RoleColor string
    }
    var rows []UserRow
    query.Scan(&rows)

    // แปลงข้อมูลเป็น JSON Format
    userMap := make(map[string]map[string]interface{})
    for _, row := range rows {
        if _, exists := userMap[row.ID]; !exists {
            userMap[row.ID] = map[string]interface{}{
                "id": row.ID, "name-th": row.NameTh, "name-en": row.NameEn,
                "avatar-url": row.Pic, "initial-role": row.InitRole, "roles": []map[string]string{},
            }
        }
        if row.RoleID != "" {
            roles := userMap[row.ID]["roles"].([]map[string]string)
            roles = append(roles, map[string]string{
                "role-id": row.RoleID, "role-name": row.RoleName, "role-color": row.RoleColor,
            })
            userMap[row.ID]["roles"] = roles
        }
    }

    var results []map[string]interface{}
    for _, v := range userMap {
        results = append(results, v)
    }
    return results, nil
}


// CheckApprovalPermission บอกว่า requester อนุมัติคำขอของ target ได้ไหม (1 = ได้)
//
// 🚩 ต้องมิเรอร์ LeaveApprovalRepo.canApprove / AttendanceApprovalRepo.canApprove ให้ครบ
// ทุกข้อ เพราะสองตัวนั้นคือคนบังคับใช้จริงตอนกด ส่วนตัวนี้แค่บอกแอปว่าจะโชว์ปุ่มไหม
// — ต่างกันเมื่อไหร่ = ปุ่มโผล่แล้วกดได้ 403
func (r *PersonnelRepo) CheckApprovalPermission(requesterID string, targetID string) (int, error) {
	// 🚩 (2026-08-28) เดิมขาดข้อนี้ไปข้อเดียว ทำให้ admin เปิดหน้าข้อมูลบุคลากร
	// "ของตัวเอง" แล้วเห็นปุ่มอนุมัติบนคำขอตัวเอง ทั้งที่ canApprove กันไว้เสมอ
	// (หน้าอนุมัติไม่เจอเพราะเส้นนั้นใช้ canApprove ตรงๆ อยู่แล้ว)
	if requesterID == targetID {
		return 0, nil
	}

	var adminCount int64
	r.db.Table("user_roles ur").Joins("JOIN role r ON ur.role_id = r.role_id").
		Where("ur.user_id = ? AND r.role_type = ?", requesterID, "admin").Count(&adminCount)
	if adminCount > 0 { return 1, nil }

	var managerCount int64
	r.db.Table("subordinate_manager_roles smr").
		Joins("JOIN user_roles mr ON smr.manager_role_id = mr.role_id"). 
		Joins("JOIN role r_manager ON mr.role_id = r_manager.role_id"). 
		Where("mr.user_id = ? AND smr.subordinate_id = ? AND r_manager.role_type = ?", requesterID, targetID, "main").
		Count(&managerCount)

	if managerCount > 0 { return 1, nil }
	return 0, nil
}


// 7. Get Personnel Data (ดึงข้อมูลส่วนตัวพนักงานตาม ID)
func (r *PersonnelRepo) GetPersonnelData(managerID, personnelID string) (map[string]interface{}, error) {
	// 1. เช็คสิทธิ์ก่อนว่า Manager มีสิทธิ์ดูคนนี้ไหม? (เหมือนเส้นอื่นๆ)
	if !r.checkPermission(managerID, personnelID) {
		return nil, errors.New("unauthorized: ไม่มีสิทธิ์ดูข้อมูลของพนักงานท่านนี้")
	}

	// 2. ดึงข้อมูลพื้นฐานจากตาราง user_info
	var user struct {
		UserID       string `gorm:"column:user_id"`
		EmployeeID   string `gorm:"column:employee_id"`
		Email        string `gorm:"column:email"`
		FullnameEng  string `gorm:"column:fullname_eng"`
		FullnameThai string `gorm:"column:fullname_thai"`
		Gender       string `gorm:"column:gender"`
		Nationality  string `gorm:"column:nationality"`
		Phone        string `gorm:"column:phone"`
		Picture      string `gorm:"column:picture"`
		RoleInit     string `gorm:"column:role_init"`
	}

	if err := r.db.Table("user_info").Where("user_id = ?", personnelID).First(&user).Error; err != nil {
		return nil, errors.New("ไม่พบข้อมูลพนักงานในระบบ")
	}

	// 3. ดึงข้อมูล Roles (ตำแหน่งการทำงาน)
	type RoleData struct {
		RoleName  string `gorm:"column:role_name"`
		RoleColor string `gorm:"column:role_color"`
	}
	var roleRows []RoleData
	r.db.Table("user_roles ur").
		Select("r.role_name, r.role_color").
		Joins("JOIN role r ON ur.role_id = r.role_id").
		Where("ur.user_id = ?", personnelID).
		Scan(&roleRows)

	// แปลงผลลัพธ์ใส่เข้าไปใน Array ของ Roles
	var roles []map[string]string
	for _, rr := range roleRows {
		roles = append(roles, map[string]string{
			"role-name":  rr.RoleName,
			"role-color": rr.RoleColor,
		})
	}

	// เพิ่ม role_init เข้าไปใน List ด้วย (ถ้ามีข้อมูล) พร้อมกำหนดสีเทาเข้ม
	if user.RoleInit != "" {
		roles = append(roles, map[string]string{
			"role-name":  user.RoleInit,
			"role-color": "535353",
		})
	}

	// 4. ประกอบร่างเป็น JSON ตาม Format ที่ Frontend ต้องการเป๊ะๆ
	return map[string]interface{}{
		"user_id":       user.UserID,
		"employee_id":   user.EmployeeID,
		"email":         user.Email,
		"fullname_eng":  user.FullnameEng,
		"fullname_thai": user.FullnameThai,
		"gender":        user.Gender,
		"nationality":   user.Nationality,
		"phone":         user.Phone,
		"roles":         roles,
		"picture":       user.Picture,
	}, nil
}

// ==========================================
// 🌟 หมวด Statistic & Working Hours
// ==========================================

// ==========================================
// 🌟 หมวด Statistic & Working Hours
// ==========================================

// ประกาศ Struct เพื่อ "บังคับลำดับ" การแสดงผล JSON
type WeekStat struct {
	Mon float64 `json:"จ."`
	Tue float64 `json:"อ."`
	Wed float64 `json:"พ."`
	Thu float64 `json:"พฤ."`
	Fri float64 `json:"ศ."`
	Sat float64 `json:"ส."`
	Sun float64 `json:"อา."`
}

type MonthStat struct {
	D1 float64 `json:"1"`; D2 float64 `json:"2"`; D3 float64 `json:"3"`; D4 float64 `json:"4"`; D5 float64 `json:"5"`
	D6 float64 `json:"6"`; D7 float64 `json:"7"`; D8 float64 `json:"8"`; D9 float64 `json:"9"`; D10 float64 `json:"10"`
	D11 float64 `json:"11"`; D12 float64 `json:"12"`; D13 float64 `json:"13"`; D14 float64 `json:"14"`; D15 float64 `json:"15"`
	D16 float64 `json:"16"`; D17 float64 `json:"17"`; D18 float64 `json:"18"`; D19 float64 `json:"19"`; D20 float64 `json:"20"`
	D21 float64 `json:"21"`; D22 float64 `json:"22"`; D23 float64 `json:"23"`; D24 float64 `json:"24"`; D25 float64 `json:"25"`
	D26 float64 `json:"26"`; D27 float64 `json:"27"`; D28 float64 `json:"28"`; D29 float64 `json:"29"`; D30 float64 `json:"30"`; D31 float64 `json:"31"`
}

type YearStat struct {
	Jan float64 `json:"ม.ค."`
	Feb float64 `json:"ก.พ."`
	Mar float64 `json:"มี.ค."`
	Apr float64 `json:"เม.ย."`
	May float64 `json:"พ.ค."`
	Jun float64 `json:"มิ.ย."`
	Jul float64 `json:"ก.ค."`
	Aug float64 `json:"ส.ค."`
	Sep float64 `json:"ก.ย."`
	Oct float64 `json:"ต.ค."`
	Nov float64 `json:"พ.ย."`
	Dec float64 `json:"ธ.ค."`
}

// 🌟 [NEW] เพิ่มฟังก์ชันนี้ต่อท้าย Struct YearStat ทันที
// เพื่อบังคับให้ Go พ่น JSON ออกมาเป็นภาษาไทยและเรียงลำดับเป๊ะๆ (ทะลวงบั๊กสระอี/สระอิ)
func (y YearStat) MarshalJSON() ([]byte, error) {
	str := fmt.Sprintf(`{"ม.ค.":%v,"ก.พ.":%v,"มี.ค.":%v,"เม.ย.":%v,"พ.ค.":%v,"มิ.ย.":%v,"ก.ค.":%v,"ส.ค.":%v,"ก.ย.":%v,"ต.ค.":%v,"พ.ย.":%v,"ธ.ค.":%v}`,
		y.Jan, y.Feb, y.Mar, y.Apr, y.May, y.Jun, y.Jul, y.Aug, y.Sep, y.Oct, y.Nov, y.Dec)
	return []byte(str), nil
}
func (r *PersonnelRepo) GetWorkingHoursStatistic(managerID, personnelID string) (map[string]interface{}, error) {
	if !r.checkPermission(managerID, personnelID) {
		return nil, errors.New("unauthorized: ไม่มีสิทธิ์ดูข้อมูลของพนักงานท่านนี้")
	}

	now := time.Now()
	currentYear := now.Year()
	currentMonth := now.Month()

	// 🌟 กำหนด "วันนี้" (ตัดเวลาทิ้ง เอาแค่วันที่) เพื่อใช้หยุดการนับ
	today := time.Date(currentYear, currentMonth, now.Day(), 0, 0, 0, 0, time.Local)

	offset := int(now.Weekday())
	startOfWeek := time.Date(currentYear, currentMonth, now.Day()-offset, 0, 0, 0, 0, time.Local)
	endOfWeek := startOfWeek.AddDate(0, 0, 6)

	startOfMonth := time.Date(currentYear, currentMonth, 1, 0, 0, 0, 0, time.Local)
	daysInMonth := startOfMonth.AddDate(0, 1, -1).Day()
	endOfMonth := time.Date(currentYear, currentMonth, daysInMonth, 0, 0, 0, 0, time.Local)

	var holidays []time.Time
	// 🚩 (2026-08-22) ข้ามวันที่ตั้ง is_working_day (องค์กรทำงานปกติ) ไม่ให้ถูกมองเป็นวันหยุด
	r.db.Table("company_holidays").Where("COALESCE(is_working_day, false) = false").
		Select("holiday_date").Pluck("holiday_date", &holidays)
	holidayMap := make(map[string]bool)
	for _, h := range holidays {
		holidayMap[h.Format("2006-01-02")] = true
	}

	// 🌟 1. นับตัวหาร Weekly (นับเฉพาะวันทำงาน และหยุดนับถ้าเลย "วันนี้" ไปแล้ว)
	workingDaysInWeek := 0
	for d := startOfWeek; !d.After(endOfWeek); d = d.AddDate(0, 0, 1) {
		if d.After(today) {
			continue // ถ้าเป็นวันพุธ-ศุกร์ (อนาคต) ให้ข้ามไปเลย ไม่เอามาเป็นตัวหาร
		}
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday && !holidayMap[d.Format("2006-01-02")] {
			workingDaysInWeek++
		}
	}

	// 🌟 2. นับตัวหาร Monthly (นับเฉพาะวันทำงาน และหยุดนับถ้าเลย "วันนี้" ไปแล้ว)
	workingDaysInMonth := 0
	for d := startOfMonth; !d.After(endOfMonth); d = d.AddDate(0, 0, 1) {
		if d.After(today) {
			continue // ถ้าเป็นวันในอนาคตของเดือนนี้ ให้ข้ามไปเลย ไม่เอามาเป็นตัวหาร
		}
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday && !holidayMap[d.Format("2006-01-02")] {
			workingDaysInMonth++
		}
	}

	// ประกาศลำดับ (Keys) ที่ต้องการให้แสดงใน JSON เป๊ะๆ
	thaiDays := map[time.Weekday]string{
		time.Sunday: "อา.", time.Monday: "จ.", time.Tuesday: "อ.",
		time.Wednesday: "พ.", time.Thursday: "พฤ.", time.Friday: "ศ.", time.Saturday: "ส.",
	}
	thaiMonths := map[time.Month]string{
		time.January: "ม.ค.", time.February: "ก.พ.", time.March: "มี.ค.",
		time.April: "เม.ย.", time.May: "พ.ค.", time.June: "มิ.ย.",
		time.July: "ก.ค.", time.August: "ส.ค.", time.September: "ก.ย.",
		time.October: "ต.ค.", time.November: "พ.ย.", time.December: "ธ.ค.",
	}

	weekKeys := []string{"อา.", "จ.", "อ.", "พ.", "พฤ.", "ศ.", "ส."}
	weekMap := make(map[string]float64)
	for _, k := range weekKeys {
		weekMap[k] = 0.0
	}

	monthKeys := []string{}
	monthMap := make(map[string]float64)
	for i := 1; i <= daysInMonth; i++ {
		k := strconv.Itoa(i)
		monthKeys = append(monthKeys, k)
		monthMap[k] = 0.0
	}

	yearKeys := []string{"ม.ค.", "ก.พ.", "มี.ค.", "เม.ย.", "พ.ค.", "มิ.ย.", "ก.ค.", "ส.ค.", "ก.ย.", "ต.ค.", "พ.ย.", "ธ.ค."}
	yearMap := make(map[string]float64)
	for _, k := range yearKeys {
		yearMap[k] = 0.0
	}

	totalMap := make(map[string]float64)
	var totalWorkingHour, weeklyWorkingHour, monthlyWorkingHour, yearlyWorkingHour float64

	// ดึงข้อมูลและคำนวณชั่วโมงทำงาน
	type AttRecord struct {
		Date     time.Time
		CheckIn  string `gorm:"column:check_in"`
		CheckOut string `gorm:"column:check_out"`
	}
	var atts []AttRecord
	r.db.Table("attendance").
		Select("date, check_in, check_out").
		Where("user_id = ? AND check_in IS NOT NULL AND check_out IS NOT NULL", personnelID).
		Scan(&atts)

	for _, att := range atts {
		if att.Date.Weekday() == time.Saturday || att.Date.Weekday() == time.Sunday || holidayMap[att.Date.Format("2006-01-02")] {
			continue
		}

		inTime, errIn := time.Parse("15:04:05", att.CheckIn)
		outTime, errOut := time.Parse("15:04:05", att.CheckOut)
		if errIn != nil || errOut != nil {
			continue
		}

		duration := outTime.Sub(inTime).Hours()
		if duration < 0 {
			duration += 24
		}
		duration = math.Round(duration*100) / 100

		totalWorkingHour += duration
		buddhistYear := strconv.Itoa(att.Date.Year() + 543)[2:]
		totalMap[buddhistYear] += duration

		if att.Date.Year() == currentYear {
			yearlyWorkingHour += duration
			yearMap[thaiMonths[att.Date.Month()]] += duration
		}

		if att.Date.Year() == currentYear && att.Date.Month() == currentMonth {
			monthlyWorkingHour += duration
			dayStr := strconv.Itoa(att.Date.Day())
			monthMap[dayStr] += duration
		}

		attDateOnly := time.Date(att.Date.Year(), att.Date.Month(), att.Date.Day(), 0, 0, 0, 0, time.Local)
		if !attDateOnly.Before(startOfWeek) && !attDateOnly.After(endOfWeek) {
			weeklyWorkingHour += duration
			weekMap[thaiDays[att.Date.Weekday()]] += duration
		}
	}

	// 🌟 3. คำนวณ Average โดยหารด้วยวันที่นับไว้ (ไม่รวมอนาคต และ ไม่รวมวันหยุด)
	weeklyAverageHour, monthlyAverageHour, yearlyAverageHour, totalAverageHour := 0.0, 0.0, 0.0, 0.0
	if workingDaysInWeek > 0 {
		weeklyAverageHour = math.Round((weeklyWorkingHour/float64(workingDaysInWeek))*100) / 100
	}
	if workingDaysInMonth > 0 {
		monthlyAverageHour = math.Round((monthlyWorkingHour/float64(workingDaysInMonth))*100) / 100
	}
	
	// สำหรับปี ขอหารแค่เดือนปัจจุบัน (เผื่อลูกพี่อยากให้มันสมจริงเหมือนกัน)
	// สมมติเดือนนี้เดือน 3 ก็หาร 3 (ไม่หาร 12)
	currentMonthNum := int(currentMonth)
	if currentMonthNum > 0 {
		yearlyAverageHour = math.Round((yearlyWorkingHour/float64(currentMonthNum))*100) / 100
	}
	
	if len(totalMap) > 0 {
		totalAverageHour = math.Round((totalWorkingHour/float64(len(totalMap)))*100) / 100
	}

	// ท่าไม้ตาย! ฟังก์ชันจับเรียง JSON ให้ลำดับเป๊ะๆ
	orderedJSON := func(keys []string, m map[string]float64) json.RawMessage {
		str := "{"
		for i, k := range keys {
			if i > 0 {
				str += ","
			}
			str += fmt.Sprintf(`"%s":%v`, k, m[k])
		}
		str += "}"
		return json.RawMessage(str)
	}

	totalKeys := []string{}
	for k := range totalMap {
		totalKeys = append(totalKeys, k)
	}
	sort.Strings(totalKeys)

	// ประกอบร่าง JSON คืนค่า
	return map[string]interface{}{
		"total-working-hour":   math.Round(totalWorkingHour*100) / 100,
		"total-average-hour":   totalAverageHour,
		"weekly-working-hour":  math.Round(weeklyWorkingHour*100) / 100,
		"weekly-average-hour":  weeklyAverageHour,
		"monthly-working-hour": math.Round(monthlyWorkingHour*100) / 100,
		"monthly-average-hour": monthlyAverageHour,
		"yearly-working-hour":  math.Round(yearlyWorkingHour*100) / 100,
		"yearly-average-hour":  yearlyAverageHour,
		"total":                orderedJSON(totalKeys, totalMap),
		"week":                 orderedJSON(weekKeys, weekMap),
		"month":                orderedJSON(monthKeys, monthMap),
		"year":                 orderedJSON(yearKeys, yearMap),
	}, nil
}

// 10. Get Filter Range (ใช้ร่วมกันได้ทั้ง สถิติ และ ประวัติเข้างาน)
func (r *PersonnelRepo) GetManagerStatFilterRange(managerID, personnelID string) (map[string]interface{}, error) {
	if !r.checkPermission(managerID, personnelID) { return nil, errors.New("unauthorized: ไม่มีสิทธิ์ดูข้อมูล") }
	var bounds struct { MinDate *time.Time `gorm:"column:min_date"`; MaxDate *time.Time `gorm:"column:max_date"` }
	r.db.Table("attendance").Select("MIN(date) as min_date, MAX(date) as max_date").Where("user_id = ?", personnelID).Scan(&bounds)
	
	start, end := time.Now(), time.Now()
	if bounds.MinDate != nil { start = *bounds.MinDate }
	if bounds.MaxDate != nil { end = *bounds.MaxDate }
	return map[string]interface{}{ "start": start.Format("2006-01-02T15:04:05.000Z"), "end": end.Format("2006-01-02T15:04:05.000Z") }, nil
}

// ==========================================
// 🌟 หมวด คำขอแก้ไขเวลาเข้างาน (Attendance Requests)
// ==========================================

// 11. Get Pending Attendance Requests
func (r *PersonnelRepo) GetAttReqPending(managerID, personnelID string) ([]map[string]interface{}, error) {
	if !r.checkPermission(managerID, personnelID) { return nil, errors.New("unauthorized") }
	type Result struct { ID int; DateFrom time.Time `gorm:"column:date_from"`; DateTo time.Time `gorm:"column:date_to"` }
	var rows []Result
	r.db.Table("attendance_requests").Select("id, date_from, date_to").Where("user_id = ? AND status = 'pending'", personnelID).Scan(&rows)
	
	var results []map[string]interface{}
	for _, row := range rows {
		results = append(results, map[string]interface{}{
			"id": fmt.Sprintf("REQ%012d", row.ID), "date-start": row.DateFrom.Format(time.RFC3339), "date-end": row.DateTo.Format(time.RFC3339),
		})
	}
	if len(results) == 0 { return []map[string]interface{}{}, nil }
	return results, nil
}

// 12. Get Recent Attendance Requests
func (r *PersonnelRepo) GetAttReqRecent(managerID, personnelID, startDate, endDate string) ([]map[string]interface{}, error) {
	if !r.checkPermission(managerID, personnelID) { return nil, errors.New("unauthorized") }
	query := r.db.Table("attendance_requests").Select("id, date_from, date_to, status").Where("user_id = ? AND status != 'pending'", personnelID)
	if startDate != "" && endDate != "" { query = query.Where("date_from >= ? AND date_from <= ?", startDate, endDate) }
	
	type Result struct { ID int; DateFrom time.Time; DateTo time.Time; Status string }
	var rows []Result
	query.Scan(&rows)
	
	var results []map[string]interface{}
	for _, row := range rows {
		results = append(results, map[string]interface{}{
			"id": fmt.Sprintf("REQ%012d", row.ID), "date-start": row.DateFrom.Format(time.RFC3339),
			"date-end": row.DateTo.Format(time.RFC3339), "status": row.Status,
		})
	}
	if len(results) == 0 { return []map[string]interface{}{}, nil }
	return results, nil
}

// 13. Get Attendance Request Filter Range
func (r *PersonnelRepo) GetAttReqFilterRange(managerID, personnelID string) (map[string]interface{}, error) {
	if !r.checkPermission(managerID, personnelID) { return nil, errors.New("unauthorized") }
	var res struct { Start *time.Time `gorm:"column:start_date"`; End *time.Time `gorm:"column:end_date"` }
	r.db.Table("attendance_requests").Select("MIN(date_from) as start_date, MAX(date_to) as end_date").Where("user_id = ?", personnelID).Scan(&res)
	start, end := time.Now(), time.Now()
	if res.Start != nil { start = *res.Start }; if res.End != nil { end = *res.End }
	return map[string]interface{}{ "start": start.Format("2006-01-02T15:04:05.000Z"), "end": end.Format("2006-01-02T15:04:05.000Z") }, nil
}
// 14. Get Attendance Request Detail (รับ baseURL มาจาก Handler แล้ว)
func (r *PersonnelRepo) GetAttReqDetail(managerID string, reqID int, baseURL string) (map[string]interface{}, error) {
    var req struct {
        UserID string; DateFrom time.Time; DateTo time.Time; StartTime string; EndTime string; Remark string; Status string; CreatedAt time.Time
    }
    if err := r.db.Table("attendance_requests").Where("id = ?", reqID).First(&req).Error; err != nil { return nil, errors.New("ไม่พบใบคำขอนี้") }
    if !r.checkPermission(managerID, req.UserID) { return nil, errors.New("unauthorized") }

    files := []map[string]interface{}{}
    r.db.Table("attendance_request_attachments").Where("attendance_request_id = ?", reqID).
        Select("original_name as \"file-name\", file_path as \"file-url\", file_type as \"file-type\", file_size as \"file-size\"").Find(&files)
    
    // 🌟 เอาที่ Hardcode IP ออก แล้วใช้ baseURL ที่รับมาจาก Parameter
    cleanBaseURL := strings.TrimRight(baseURL, "/") // ตัด / ตัวสุดท้ายออก (ถ้ามี)
    for i := range files {
        if path, ok := files[i]["file-url"].(string); ok && path != "" && !strings.HasPrefix(path, "http") {
            cleanPath := strings.TrimLeft(path, "/") // ตัด / ตัวหน้าสุดออก (ถ้ามี)
            files[i]["file-url"] = fmt.Sprintf("%s/%s", cleanBaseURL, cleanPath) // ประกอบร่างใหม่
        }
    }

    var app struct { ApproverName string; ApproveRole string; Reason string; CreatedAt time.Time }
    r.db.Table("attendance_approvals").Where("attendance_request_id = ?", reqID).First(&app)

    if app.ApproveRole == "" { // หาคนอนุมัติล่วงหน้าถ้ายัง Pending
        r.db.Table("subordinate_manager_roles smr").Select("r.role_name").Joins("JOIN role r ON smr.manager_role_id = r.role_id").
            Where("smr.subordinate_id = ? AND r.role_type = ?", req.UserID, "main").Limit(1).Scan(&app.ApproveRole)
    }

    return map[string]interface{}{
        "request-detail": map[string]interface{}{
            "date-from": req.DateFrom.Format(time.RFC3339), "date-to": req.DateTo.Format(time.RFC3339),
            "time-start": req.StartTime[:5], "time-end": req.EndTime[:5], "remark": req.Remark, "evidence-files": files,
        },
        "approve-detail": map[string]interface{}{
            "status": req.Status, "approve-role": app.ApproveRole, "approver": app.ApproverName,
            "reason": app.Reason, "approve-date": app.CreatedAt.Format(time.RFC3339),
        },
    }, nil
}
// ==========================================
// 🌟 หมวด ประวัติการเข้างาน (Attendance History)
// ==========================================

// 15. Get Attendance History
func (r *PersonnelRepo) GetAttendanceHistory(managerID, personnelID, startDate, endDate string) ([]map[string]interface{}, error) {
	if !r.checkPermission(managerID, personnelID) { return nil, errors.New("unauthorized") }
	
	type AttRec struct { Date time.Time; CheckIn *string `gorm:"column:check_in"`; CheckOut *string `gorm:"column:check_out"` }
	var records []AttRec
	query := r.db.Table("attendance").Select("date, check_in::text, check_out::text").Where("user_id = ?", personnelID)
	if startDate != "" && endDate != "" { query = query.Where("date >= ? AND date <= ?", startDate, endDate) }
	query.Order("date DESC").Scan(&records)

	// ดึงข้อมูลการลาที่อนุมัติแล้วมาเพื่อเช็คสถานะ leavePeriod
	type LeaveReq struct { DateFrom time.Time; DateTo time.Time; FromMorn bool `gorm:"column:from_date_morning"`; ToMorn bool `gorm:"column:to_date_morning"` }
	var leaves []LeaveReq
	leaveQ := r.db.Table("leave_requests").Where("user_id = ? AND status = 'approved'", personnelID)
	if startDate != "" && endDate != "" { leaveQ = leaveQ.Where("date_from <= ? AND date_to >= ?", endDate, startDate) }
	leaveQ.Scan(&leaves)

	thaiDOW := []string{"อาทิตย์", "จันทร์", "อังคาร", "พุธ", "พฤหัสบดี", "ศุกร์", "เสาร์"}
	var results []map[string]interface{}

	for _, rec := range records {
		cIn, cOut := interface{}(nil), interface{}(nil)
		if rec.CheckIn != nil { cIn = (*rec.CheckIn)[:5] }
		if rec.CheckOut != nil { cOut = (*rec.CheckOut)[:5] }

		leavePeriod := "NONE"
		for _, lv := range leaves {
			if (rec.Date.Equal(lv.DateFrom) || rec.Date.After(lv.DateFrom)) && (rec.Date.Equal(lv.DateTo) || rec.Date.Before(lv.DateTo)) {
				isStart := rec.Date.Equal(lv.DateFrom)
				isEnd := rec.Date.Equal(lv.DateTo)
				if isStart && isEnd {
					if lv.FromMorn && !lv.ToMorn { leavePeriod = "FULL_DAY" } else if lv.FromMorn && lv.ToMorn { leavePeriod = "MORNING" } else if !lv.FromMorn && !lv.ToMorn { leavePeriod = "AFTERNOON" } else { leavePeriod = "FULL_DAY" }
				} else if isStart {
					if lv.FromMorn { leavePeriod = "FULL_DAY" } else { leavePeriod = "AFTERNOON" }
				} else if isEnd {
					if !lv.ToMorn { leavePeriod = "FULL_DAY" } else { leavePeriod = "MORNING" }
				} else { leavePeriod = "FULL_DAY" }
				break
			}
		}

		results = append(results, map[string]interface{}{
			"date": rec.Date.Format("2006-01-02"), "dow": thaiDOW[int(rec.Date.Weekday())],
			"checkIn": cIn, "checkOut": cOut, "leavePeriod": leavePeriod,
		})
	}
	if len(results) == 0 { return []map[string]interface{}{}, nil }
	return results, nil
}

func (r *PersonnelRepo) GetPersonnelStatistic(managerID, personnelID string, targetYear int) (map[string]interface{}, error) {
	// 1. 🛡️ เช็คสิทธิ์ (ถ้าลูกพี่มีฟังก์ชันนี้แล้ว)
	if !r.checkPermission(managerID, personnelID) {
		return nil, errors.New("unauthorized: ไม่มีสิทธิ์ดูข้อมูลของพนักงานท่านนี้")
	}

	// 2. 📅 โหลดขอบเขตปีงบประมาณ
	// 🚩 แก้ (2026-08-13): เดิมอ่าน config วันตัดรอบ "ปัจจุบัน" มาคำนวณขอบเขตของปีงบไหนก็ได้
	// ทำให้พอ admin แก้วันตัดรอบ ช่วงวันที่ของปีงบเก่าๆ เพี้ยนตามไปด้วยย้อนหลัง
	// ตอนนี้อ่านจากตาราง budget_years ที่แช่แข็งขอบเขตจริงของแต่ละปีไว้แทน
	var period struct {
		Start *time.Time `gorm:"column:date_start"`
		End   *time.Time `gorm:"column:date_end"`
	}
	r.db.Table("budget_years").Select("date_start, date_end").
		Where("year = ?", targetYear).Scan(&period)

	var startDate, endDate time.Time
	if period.Start != nil && period.End != nil {
		startDate = *period.Start
		endDate = *period.End
	} else {
		// ยังไม่มีช่วงของปีนี้ในตาราง (เช่นปีอนาคตที่ยังไม่มีใครแตะ) — สร้าง/หาให้ผ่าน
		// GetBudgetYear แล้วอ่านซ้ำ ถ้ายังไม่ได้จริงๆ ค่อย fallback เป็นปีปฏิทิน
		startDate = time.Date(targetYear, 1, 1, 0, 0, 0, 0, time.Local)
		endDate = startDate.AddDate(1, 0, 0).AddDate(0, 0, -1)
		if _, err := GetBudgetYear(r.db, startDate); err == nil {
			r.db.Table("budget_years").Select("date_start, date_end").
				Where("year = ?", targetYear).Scan(&period)
			if period.Start != nil && period.End != nil {
				startDate = *period.Start
				endDate = *period.End
			}
		}
	}

	// 3. ⏱️ โหลด Config เวลาทำงาน
	//
	// 🚩 แก้ (2026-09-01) เดิมตรงนี้อ่าน system_configs เองและดึงมาแค่ `check-in-time`
	// ค่าอื่นในชุดเดียวกันเลยไม่มีใครใช้ — จุดนับขาดงานข้างล่างจึงฝังเลข 16 ไว้แทน
	// ตอนนี้ใช้ตัวอ่านกลาง `ReadAttendanceTimeConfig` ตัวเดียวกับที่ user_handler ใช้
	attConfig := ReadAttendanceTimeConfig(r.db)
	checkInLimit, _ := time.Parse("15:04:05", fmt.Sprintf("%02d:%02d:00", attConfig.CheckInTime.Hour, attConfig.CheckInTime.Minute))
	// เกณฑ์สายสำหรับวันที่ลาครึ่งเช้า (เริ่มงานตอนบ่าย)
	checkInLeaveLimit, _ := time.Parse("15:04:05", fmt.Sprintf("%02d:%02d:00", attConfig.CheckInLeaveTime.Hour, attConfig.CheckInLeaveTime.Minute))

	// 4. 🏖️ โหลดวันหยุดบริษัท/ราชการ
	var holidays []time.Time
	// 🚩 (2026-08-22) ข้ามวันที่ตั้ง is_working_day (องค์กรทำงานปกติ เช่น วันแรงงาน)
	r.db.Table("company_holidays").
		Select("holiday_date").
		Where("holiday_date >= ? AND holiday_date <= ? AND COALESCE(is_working_day, false) = false", startDate, endDate).
		Pluck("holiday_date", &holidays)

	holidayMap := make(map[string]bool)
	for _, h := range holidays {
		holidayMap[h.Format("2006-01-02")] = true
	}

	// 5. 💼 คำนวณวันทำงานทั้งหมด (ตัดเสาร์-อาทิตย์ และวันหยุดออก)
	totalWorkDays := 0
	workDayMap := make(map[string]bool)
	now := time.Now()

	for d := startDate; !d.After(endDate); d = d.AddDate(0, 0, 1) {
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			continue // ตัดเสาร์อาทิตย์
		}
		dateStr := d.Format("2006-01-02")
		if holidayMap[dateStr] {
			continue // ตัดวันหยุดราชการ
		}
		totalWorkDays++

		// มาร์กไว้ว่าเป็น "วันทำงานในอดีตจนถึงปัจจุบัน" (เพื่อใช้คำนวณการขาดงาน/มาสาย)
		if !d.After(now) {
			workDayMap[dateStr] = true
		}
	}

	// ... (ส่วนที่ 5 จบตรงที่ประกาศตัวแปร workDayMap) ...

    // --- 🌟 ส่วนที่ 6.5: โหลดข้อมูลการลาเพื่อเอามาหักลบวันขาดงาน (Absent) ---
    type LeaveReq struct {
        LeaveType       string    `gorm:"column:name_en"`
        DateFrom        time.Time `gorm:"column:date_from"`
        DateTo          time.Time `gorm:"column:date_to"`
        FromDateMorning bool      `gorm:"column:from_date_morning"`
        ToDateMorning   bool      `gorm:"column:to_date_morning"`
    }
    var leaves []LeaveReq
    r.db.Table("leave_requests lr").
        Select("lt.name_en, lr.date_from, lr.date_to, lr.from_date_morning, lr.to_date_morning").
        Joins("JOIN leave_types lt ON lr.leave_type = lt.name_en").
        Where("lr.user_id = ? AND lr.status = 'approved' AND lr.date_from <= ? AND lr.date_to >= ?", personnelID, endDate, startDate).
        Scan(&leaves)

    leaveDaysMap := make(map[string]float64) // 🌟 พระเอกที่หายไป กลับมาแล้ว!

    // 🚩 (2026-09-01) วันที่ "ลาครึ่งเช้า" = เจ้าตัวเริ่มงานตอนบ่าย เกณฑ์ตัดสินมาสาย
    // ของวันนั้นจึงต้องเป็น check-in-leave-time (ค่าเริ่มต้น 13:00) ไม่ใช่ 08:30
    // เดิมใช้ 08:30 กับทุกวัน -> คนลาครึ่งเช้าที่เช็คอิน 13:00 ตรงเวลาเป๊ะ
    // ก็ถูกนับว่าสาย 4 ชั่วโมงครึ่งทุกครั้ง
    morningLeaveDays := make(map[string]bool)

    for _, l := range leaves {
        for d := l.DateFrom; !d.After(l.DateTo); d = d.AddDate(0, 0, 1) {
            if d.Before(startDate) || d.After(endDate) {
                continue 
            }
            dateStr := d.Format("2006-01-02")
            if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday || holidayMap[dateStr] {
                continue 
            }

            dayVal := 1.0
            if d.Format("2006-01-02") == l.DateFrom.Format("2006-01-02") && !l.FromDateMorning {
                dayVal -= 0.5 
            }
            if d.Format("2006-01-02") == l.DateTo.Format("2006-01-02") && l.ToDateMorning {
                dayVal -= 0.5
                // ลาจบตอนเที่ยง = ลาครึ่งเช้า -> วันนั้นเริ่มงานช่วงบ่าย
                morningLeaveDays[dateStr] = true
            }

            if !d.After(now) {
                leaveDaysMap[dateStr] += dayVal // 🌟 เก็บค่าว่าวันนี้ลาไปกี่วัน (1.0 หรือ 0.5)
            }
        }
    }

    // --- (ส่วนที่ 7: โหลดข้อมูลการสแกนเข้างาน ... โค้ดที่เหลือต่อจากนี้เหมือนเดิมเป๊ะๆ) ---

	

	// --- (ส่วนที่ 7: โหลดข้อมูลการสแกนเข้างาน) ---
    type AttRecord struct {
        Date     time.Time
        CheckIn  string `gorm:"column:check_in"`
        CheckOut string `gorm:"column:check_out"` // 🌟 เพิ่ม CheckOut เข้ามาเช็ค
    }
    var atts []AttRecord
    r.db.Table("attendance").
        Select("date, check_in, check_out"). // 🌟 Select check_out มาด้วย
        Where("user_id = ? AND date >= ? AND date <= ?", personnelID, startDate, now).
        Scan(&atts)

    attMap := make(map[string]bool)
    onTimeCount := 0
    lateCount := 0

    for _, a := range atts {
        dateStr := a.Date.Format("2006-01-02")
        if !workDayMap[dateStr] {
            continue
        }

        // 🌟 [เงื่อนไขใหม่] ต้องมีทั้ง Check-In และ Check-Out เท่านั้นถึงจะนับว่ามาทำงาน
        if a.CheckIn != "" && a.CheckOut != "" {
            attMap[dateStr] = true // มาร์กว่า "มาทำงานสมบูรณ์"

            t, err := time.Parse("15:04:05", a.CheckIn)
            if err == nil {
                // เกณฑ์สายของวันนั้น — ลาครึ่งเช้าใช้เวลาเข้างานช่วงบ่ายแทน
                limit := checkInLimit
                if morningLeaveDays[dateStr] {
                    limit = checkInLeaveLimit
                }
                if t.After(limit) {
                    lateCount++
                } else {
                    onTimeCount++
                }
            }
        } else {
            // ถ้า Check-In หรือ Check-Out หายไปอย่างใดอย่างหนึ่ง 
            // เราจะไม่เซ็ต attMap[dateStr] = true ซึ่งจะทำให้มันไปตกที่ Absent ในข้อถัดไป
            attMap[dateStr] = false 
        }
    }

    // --- (ส่วนที่ 8: คำนวณวันขาดงาน Absent) ---
    absentCount := 0
    for dateStr, isWorkDay := range workDayMap {
        if !isWorkDay {
            continue
        }

        // 🌟 ถ้าไม่มีใน attMap หรือค่าใน attMap เป็น false (แปลว่า record ไม่สมบูรณ์)
        // และวันนั้นไม่ได้ลาเต็มวัน -> นับเป็นขาดงาน
        hasFullRecord := attMap[dateStr] 
        
        if hasFullRecord {
            continue // มี record สมบูรณ์ ไม่ขาด
        }

        if leaveDaysMap[dateStr] >= 1.0 {
            continue // ลาเต็มวันแล้ว ไม่ขาด
        }

        // 💡 ดักบั๊ก UX: ถ้าเป็น "วันนี้" และยังไม่ถึงเวลาเลิกงาน อย่าเพิ่งนับว่าขาด
        // เพราะ record ยังไม่สมบูรณ์ (เขายังไม่กดออก)
        //
        // 🚩 แก้ (2026-09-01) เดิมฝังเลข 16 ไว้พร้อมคอมเมนต์ว่า "สมมติเวลาเลิกงาน
        // มาตรฐานคือ 16:00" (และคอมเมนต์บรรทัดบนเขียน 17:00 ขัดกันเองอีก) ทั้งที่
        // ไฟล์นี้โหลด config มาใช้อยู่แล้ว -> องค์กรที่เลิกงาน 18:00 จะถูกนับว่า
        // ขาดงานตั้งแต่ 16:00 ทั้งที่ยังทำงานอยู่ ตอนนี้ใช้ `check-out-time` จริง
        // และเทียบเป็นนาทีรวมเพื่อไม่ให้นาทีหล่นหายเหมือนที่อื่น
        nowMin := now.Hour()*60 + now.Minute()
        if dateStr == now.Format("2006-01-02") && nowMin < attConfig.CheckOutTime.Minutes() {
            continue
        }

        absentCount++
    }

	// --- 🌟 แก้ไขส่วนที่ 9: ดึงโควตา "และ" วันที่ใช้ไปแล้วจาก leave_balances เลย ---
    type Balance struct {
        LeaveType   string  `gorm:"column:name_en"`
        DaysAllowed float64 `gorm:"column:days_allowed"`
        DaysUsed    float64 `gorm:"column:days_used"` // 🌟 เพิ่มบรรทัดนี้
    }
    var balances []Balance
    r.db.Table("leave_balances lb").
        Select("lt.name_en, lb.days_allowed, lb.days_used"). // 🌟 Select days_used มาด้วย
        Joins("JOIN leave_types lt ON lb.leave_type_id = lt.id").
        Where("lb.user_id = ? AND (lb.year = ? OR lb.year IS NULL)", personnelID, targetYear).
        Scan(&balances)

    quotaMap := make(map[string]float64)
    usedMap := make(map[string]float64) // 🌟 สร้าง Map เก็บยอดที่ใช้

    for _, b := range balances {
        quotaMap[b.LeaveType] = b.DaysAllowed
        usedMap[b.LeaveType] = b.DaysUsed // 🌟 เก็บยอดที่ใช้เข้า Map
    }

    // --- 🌟 แก้ไขส่วนที่ 10: ประกอบร่าง JSON ---
    allLeaveTypes := []string{"sick", "personal", "vacation", "maternity", "paternity", "parental"}
    leavesMap := make(map[string]interface{})
    totalLeaveDays := 0.0
    totalOverLeave := 0.0

    for _, lt := range allLeaveTypes {
        used := usedMap[lt]   // 🌟 ดึงยอดที่ใช้จาก Map 
        quota := quotaMap[lt]

        if used > quota {
            totalOverLeave += (used - quota)
        }
        totalLeaveDays += used

        leavesMap[lt] = map[string]interface{}{
            "used_days":  used,
            "quota_days": quota,
        }
    }

    // 11. 🚀 คืนค่ากลับให้ Handler
    return map[string]interface{}{
        "total_work_days":  totalWorkDays,
        "actual_work_days": float64(totalWorkDays) - totalLeaveDays, 
        "attendance_detail": map[string]interface{}{
            "on_time_days": onTimeCount,
            "late_days":    lateCount,
            "absent_days":  absentCount, // ⚠️ หมายเหตุ: Logic ขาดงานตรงนี้อาจจะต้องปรับตามถ้าจะนับวันลาด้วย
        },
        "leave_detail": map[string]interface{}{
            "total_leave_days": totalLeaveDays,
            "over_leave_days":  totalOverLeave,
            "leaves":           leavesMap,
        },
    }, nil
}
// CurrentBudgetYear คืนเลขปีงบประมาณที่ครอบ "วันนี้" (ให้ handler ใช้เป็น default
// แทนปีปฏิทิน — สถิติทั้งหมดอิงปีงบ ไม่ใช่ปี ค.ศ.)
func (r *PersonnelRepo) CurrentBudgetYear() (int, error) {
	year, _, _, err := GetCurrentBudgetPeriod(r.db)
	return year, err
}
