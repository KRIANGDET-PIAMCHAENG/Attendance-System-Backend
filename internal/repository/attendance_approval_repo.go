package repository

import (
	"errors"
	"fmt"
	//"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

type AttendanceApprovalRepo struct {
	db *gorm.DB
}

func NewAttendanceApprovalRepo(db *gorm.DB) *AttendanceApprovalRepo {
	return &AttendanceApprovalRepo{db: db}
}

// checkPermission เช็คสิทธิ์ "ดูข้อมูล" เท่านั้น (ใช้กับ GetRequestDetail) — ไม่จำกัด role_type ของหัวหน้า
// นโยบาย: หัวหน้าตำแหน่งเพิ่มเติม (role_type ใดก็ได้ที่ผูกใน subordinate_manager_roles) ดูข้อมูลลูกน้องได้ทั้งหมด
// แต่อนุมัติ/ปฏิเสธไม่ได้ (ดู canApprove ด้านล่างที่จำกัดเฉพาะ role_type='main'/admin)
// 🚩 (2026-09-02) ตรรกะย้ายไป `CanViewPersonnel` (attendance_rules.go) — ดูเหตุผล
// ที่ PersonnelRepo.checkPermission
func (r *AttendanceApprovalRepo) checkPermission(managerID, targetUserID string) bool {
	return CanViewPersonnel(r.db, managerID, targetUserID)
}

// canApprove เช็คสิทธิ์ก่อนอนุมัติ/ปฏิเสธจริง — ต้องเป็น admin หรือหัวหน้าตัวจริงของเจ้าของคำขอ ห้าม self-approve เสมอ
// (มิเรอร์ logic เดียวกับ LeaveApprovalRepo.canApprove)
func (r *AttendanceApprovalRepo) canApprove(managerID, targetUserID string) bool {
	if managerID == targetUserID {
		return false // ห้ามอนุมัติ/ปฏิเสธคำขอของตัวเองเสมอ
	}
	var adminCount int64
	r.db.Table("user_roles ur").Joins("JOIN role r ON ur.role_id = r.role_id").
		Where("ur.user_id = ? AND r.role_type = ?", managerID, "admin").Count(&adminCount)
	if adminCount > 0 {
		return true
	}
	var subCount int64
	r.db.Table("subordinate_manager_roles smr").
		Joins("JOIN user_roles mr ON smr.manager_role_id = mr.role_id").
		Joins("JOIN role r_manager ON mr.role_id = r_manager.role_id").
		Where("mr.user_id = ? AND smr.subordinate_id = ? AND r_manager.role_type = ?", managerID, targetUserID, "main").
		Count(&subCount)
	return subCount > 0
}

func (r *AttendanceApprovalRepo) GetPending(managerID string) ([]map[string]interface{}, error) {
	type Result struct {
		ID     int    `gorm:"column:id"`
		UserID string `gorm:"column:user_id"`
		Name   string `gorm:"column:fullname_thai"`
	}
	var rows []Result

	r.db.Table("attendance_requests ar").
		Select("DISTINCT ar.id, ar.user_id, ui.fullname_thai").
		Joins("JOIN user_info ui ON ar.user_id = ui.user_id").
		Joins("JOIN subordinate_manager_roles smr ON ar.user_id = smr.subordinate_id").
		Joins("JOIN user_roles ur ON smr.manager_role_id = ur.role_id").
		Where("ur.user_id = ? AND ar.status = 'pending'", managerID).
		Scan(&rows)

	var results []map[string]interface{}
	for _, row := range rows {
		results = append(results, map[string]interface{}{
			"name":         row.Name,
			"attendanceId": fmt.Sprintf("REQ%012d", row.ID),
		})
	}
	if len(results) == 0 { return []map[string]interface{}{}, nil }
	return results, nil
}

func (r *AttendanceApprovalRepo) GetRecent(managerID, start, end string) ([]map[string]interface{}, error) {
    type Result struct {
        ID        int       `gorm:"column:id"`
        Name      string    `gorm:"column:fullname_thai"`
        Status    string    `gorm:"column:status"`
        CreatedAt time.Time `gorm:"column:created_at"` // 🌟 รับค่า created_at มากันเหนียว
    }
    var rows []Result

    // 🌟 เติม DISTINCT และดึง ar.created_at ออกมาด้วยเพื่อไม่ให้ Postgres งอแงตอน Order By
    query := r.db.Table("attendance_requests ar").
        Select("DISTINCT ar.id, ui.fullname_thai, ar.status, ar.created_at").
        Joins("JOIN user_info ui ON ar.user_id = ui.user_id").
        Joins("JOIN subordinate_manager_roles smr ON ar.user_id = smr.subordinate_id").
        Joins("JOIN user_roles ur ON smr.manager_role_id = ur.role_id").
        Where("ur.user_id = ? AND ar.status != 'pending'", managerID)

    if start != "" && end != "" {
        query = query.Where("ar.date_from >= ? AND ar.date_from <= ?", start, end)
    }
    
    // เรียงลำดับจากใหม่ไปเก่า
    query.Order("ar.created_at DESC").Scan(&rows)

    var results []map[string]interface{}
    for _, row := range rows {
        results = append(results, map[string]interface{}{
            "name":         row.Name,
            "status":       row.Status,
            "attendanceId": fmt.Sprintf("REQ%012d", row.ID),
        })
    }
    
    if len(results) == 0 { 
        return []map[string]interface{}{}, nil 
    }
    return results, nil
}

func (r *AttendanceApprovalRepo) GetFilterRange(managerID string) (map[string]interface{}, error) {
	var res struct {
		Start *time.Time `gorm:"column:min_date"`
		End   *time.Time `gorm:"column:max_date"`
	}
	r.db.Table("attendance_requests ar").
		Select("MIN(ar.date_from) as min_date, MAX(ar.date_to) as max_date").
		Joins("JOIN subordinate_manager_roles smr ON ar.user_id = smr.subordinate_id").
		Joins("JOIN user_roles ur ON smr.manager_role_id = ur.role_id").
		Where("ur.user_id = ?", managerID).
		Scan(&res)

	start, end := time.Now(), time.Now()
	if res.Start != nil { start = *res.Start }
	if res.End != nil { end = *res.End }
	return map[string]interface{}{
		"start": start.Format("2006-01-02T15:04:05.000Z"),
		"end":   end.Format("2006-01-02T15:04:05.000Z"),
	}, nil
}
// 🌟 แก้ Repo: รับตัวแปร baseURL เข้ามา
func (r *AttendanceApprovalRepo) GetRequestDetail(managerID string, reqID int, baseURL string) (map[string]interface{}, error) {
    var req struct {
        UserID    string    `gorm:"column:user_id"`
        Name      string    `gorm:"column:fullname_thai"`
        InitRole  string    `gorm:"column:role_init"`
        Avatar    string    `gorm:"column:picture"`
        DateFrom  time.Time `gorm:"column:date_from"`
        DateTo    time.Time `gorm:"column:date_to"`
        StartTime string    `gorm:"column:start_time"`
        EndTime   string    `gorm:"column:end_time"`
        Remark    string    `gorm:"column:remark"`
        Status    string    `gorm:"column:status"`
        CreatedAt time.Time `gorm:"column:created_at"`
    }
    if err := r.db.Table("attendance_requests ar").
        Select("ar.*, ui.fullname_thai, ui.role_init, ui.picture").
        Joins("JOIN user_info ui ON ar.user_id = ui.user_id").
        Where("ar.id = ?", reqID).First(&req).Error; err != nil {
        return nil, errors.New("request not found")
    }

    // 🚩 เช็คสิทธิ์ก่อนให้ดูรายละเอียด: ต้องเป็นเจ้าของเอง/admin/หัวหน้า (ตำแหน่งไหนก็ได้) ของเจ้าของคำขอ
    if !r.checkPermission(managerID, req.UserID) {
        return nil, ErrNoPermission
    }

    files := []map[string]interface{}{}
    r.db.Table("attendance_request_attachments").Where("attendance_request_id = ?", reqID).
        Select("original_name as \"file-name\", file_path as \"file-url\", file_type as \"file-type\", file_size as \"file-size\"").Find(&files)
    
    // 🌟 เอา Hardcode IP ออก! ใช้ baseURL ที่ส่งมาจาก Handler แทน
    for i := range files {
        if path, ok := files[i]["file-url"].(string); ok && !strings.HasPrefix(path, "http") {
            path = strings.ReplaceAll(path, "\\", "/")
            if path[0] == '/' {
                path = path[1:]
            }
            files[i]["file-url"] = baseURL + path
        }
    }

    var app struct {
        ApproverID  string    `gorm:"column:approver_id"`
        ApproveRole string    `gorm:"column:approve_role"`
        Reason      string    `gorm:"column:reason"`
        CreatedAt   time.Time `gorm:"column:created_at"`
    }
    r.db.Table("attendance_approvals").Where("attendance_request_id = ?", reqID).Limit(1).Find(&app)

    var approverName string
    if app.ApproverID != "" {
        r.db.Table("user_info").Where("user_id = ?", app.ApproverID).Select("fullname_thai").Scan(&approverName)
    }

    if app.ApproveRole == "" {
        r.db.Table("user_roles ur").Joins("JOIN role r ON ur.role_id = r.role_id").
            Where("ur.user_id = ? AND r.role_type = 'main'", managerID).Select("r.role_name").Limit(1).Scan(&app.ApproveRole)
    }

    var approveDateStr interface{} = "" 
    if !app.CreatedAt.IsZero() {
        approveDateStr = app.CreatedAt.Format("2006-01-02T15:04:05")
    }

    return map[string]interface{}{
        "request-detail": map[string]interface{}{
            "date-from":      req.DateFrom.Format("2006-01-02T15:04:05"),
            "date-to":        req.DateTo.Format("2006-01-02T15:04:05"),
            "time-start":     req.StartTime,
            "time-end":       req.EndTime,
            "remark":         req.Remark,
            // 🚩 (2026-09-02) เดิมอ่าน created_at ขึ้นมาแล้วแต่ไม่ได้ส่งกลับ ทำให้หน้า
            // รายละเอียดโชว์ได้แค่ "เวลาที่อนุมัติ" ไม่รู้ว่าคำขอถูกยื่นตั้งแต่เมื่อไหร่
            // (ฝั่งใบลาส่ง request-date อยู่แล้ว — ทำให้เท่ากัน)
            "request-date":   req.CreatedAt.Format("2006-01-02T15:04:05"),
            "evidence-files": files,
        },
        "approve-detail": map[string]interface{}{
            "status":       req.Status,
            "approve-role": app.ApproveRole,
            "approver":     approverName,
            "reason":       app.Reason,
            "approve-date": approveDateStr,
            // 🚩 (2026-08-28) สิทธิ์อนุมัติรายคำขอ — เหตุผลเดียวกับฝั่งใบลา
            // (ดู leave_approval_repo.go GetRequestDetail)
            "can-approve": r.canApprove(managerID, req.UserID),
        },
        "user-detail": map[string]interface{}{
            "avatar-url": req.Avatar,
            "name":       req.Name,
            "init-role":  req.InitRole,
        },
    }, nil
}

// 🌟 ฟังก์ชันอนุมัติ พร้อมแก้ตาราง Attendance
func (r *AttendanceApprovalRepo) ApproveRejectRequest(managerID string, reqID int, status, reason, signaturePath string) error {
	var manager struct { 
        Name string `gorm:"column:fullname_thai"` 
    }
	r.db.Table("user_info").Where("user_id = ?", managerID).Select("fullname_thai").First(&manager)
	var approveRole string
	r.db.Table("user_roles ur").Joins("JOIN role r ON ur.role_id = r.role_id").
		Where("ur.user_id = ? AND r.role_type = 'main'", managerID).Select("r.role_name").Limit(1).Scan(&approveRole)

	// ดึงข้อมูล Request เอาไว้ไปหยอดลงตาราง Attendance จริงๆ
	var req struct {
		UserID    string    `gorm:"column:user_id"`
		DateFrom  time.Time `gorm:"column:date_from"`
		DateTo    time.Time `gorm:"column:date_to"`
		StartTime string    `gorm:"column:start_time"`
		EndTime   string    `gorm:"column:end_time"`
		Status    string    `gorm:"column:status"`
	}
	// 🚩 (2026-09-02) เดิมกลืน error ของการอ่านทิ้ง — reqID ที่ไม่มีอยู่จริงจะได้
	// struct เปล่า แล้วเดินต่อจนจบแบบ "สำเร็จ" ทั้งที่ไม่มีอะไรถูกอัปเดตเลย
	if err := r.db.Table("attendance_requests").Where("id = ?", reqID).First(&req).Error; err != nil {
		return err
	}

	// ตัดสินได้เฉพาะใบที่ยังรออยู่ — ฝั่งนี้เดิมไม่มีด่านอะไรเลยแม้แต่กันกดย้ำ
	// (ดูเหตุผลเต็มที่ ErrAlreadyDecided)
	if req.Status != "pending" {
		return ErrAlreadyDecided
	}

	// 🚩 เช็คสิทธิ์ก่อนอนุมัติ/ปฏิเสธ: ต้องเป็น admin หรือหัวหน้าตัวจริงของเจ้าของคำขอ ห้าม self-approve
	if !r.canApprove(managerID, req.UserID) {
		return ErrNoPermission
	}

	// Transaction
	return r.db.Transaction(func(tx *gorm.DB) error {
		// 1. Update สถานะคำขอ
		if err := tx.Table("attendance_requests").Where("id = ?", reqID).Update("status", status).Error; err != nil { return err }

		// 2. บันทึกคนอนุมัติ
		var count int64
		tx.Table("attendance_approvals").Where("attendance_request_id = ?", reqID).Count(&count)
		if count > 0 {
			tx.Table("attendance_approvals").Where("attendance_request_id = ?", reqID).Updates(map[string]interface{}{
				"approver_id": managerID, // 🌟 เปลี่ยนมาเซฟ ID แทน
                "approve_role": approveRole, 
                "status": status, // 🌟 เพิ่มสถานะ
                "reason": reason, 
                "signature_path": signaturePath, 
                "created_at": time.Now(),
			})
		} else {
			tx.Table("attendance_approvals").Create(map[string]interface{}{
				"attendance_request_id": reqID, 
                "approver_id": managerID, // 🌟 เปลี่ยนมาเซฟ ID แทน
                "approve_role": approveRole, 
                "status": status, // 🌟 เพิ่มสถานะ
                "reason": reason, 
                "signature_path": signaturePath, 
                "created_at": time.Now(),
			})
		}

		// 🌟 3. [สำคัญมาก] ถ้ากด "approved" ให้แก้ตาราง attendance ด้วย!
		if status == "approved" {
			for d := req.DateFrom; !d.After(req.DateTo); d = d.AddDate(0, 0, 1) {
				dateStr := d.Format("2006-01-02")
				// หยอดข้อมูล (ถ้ามีอยู่แล้วให้ Update ทับ ถ้ายังไม่มีให้สร้างใหม่)
				var attCount int64
				tx.Table("attendance").Where("user_id = ? AND date = ?", req.UserID, dateStr).Count(&attCount)
				if attCount > 0 {
					tx.Table("attendance").Where("user_id = ? AND date = ?", req.UserID, dateStr).Updates(map[string]interface{}{
						"check_in": req.StartTime, "check_out": req.EndTime, "updated_at": time.Now(),
					})
				} else {
					tx.Table("attendance").Create(map[string]interface{}{
						"user_id": req.UserID, "date": dateStr, "check_in": req.StartTime, "check_out": req.EndTime, "created_at": time.Now(), "updated_at": time.Now(),
					})
				}
			}
		}
		return nil
	})
}