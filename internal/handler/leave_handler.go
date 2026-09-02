package handler

import (
	"log"
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"my-app/internal/repository"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type LeaveHandler struct {
	repo *repository.UserRepo

	// 🚩 (2026-09-03) แจ้งเตือนถึงหัวหน้าถูกสร้างจากฝั่งแอปอย่างเดียวมาตลอด
	// (แอปยิง POST /api/notifications/send-request เองหลังสร้างคำขอสำเร็จ)
	// ถ้าแอปถูกปิด/เน็ตหลุดตรงจังหวะนั้น คำขอเข้าระบบแล้วแต่หัวหน้าไม่มีวันรู้
	// ตอนนี้ server เป็นคนสร้างเองในทรานแซกชันเดียวกับการรับคำขอ
	notifRepo *repository.NotificationRepo
}

func NewLeaveHandler(repo *repository.UserRepo, notifRepo *repository.NotificationRepo) *LeaveHandler {
	return &LeaveHandler{repo: repo, notifRepo: notifRepo}
}

func (h *LeaveHandler) CreateLeaveRequest(c *gin.Context) {
	var req repository.CreateLeaveRequest

	// 1. Bind ข้อมูล Text (leave-type, date-from, remark, etc.)
	if err := c.ShouldBind(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid Form Data", "details": err.Error()})
		return
	}

	// 2. ดึง User ID ออกมาจาก Context (JWT)
	userID := c.MustGet("user_id").(string)

	// 🚩 เช็ค required-remark/required-evidence-file/request-need-signature ตาม leave_config
	// ของประเภทลานั้น — เดิม backend ไม่เช็คเลย พึ่ง frontend อย่างเดียว (bypass ได้ถ้ายิง API ตรง)
	if settings, err := h.repo.GetLeaveSettings(req.LeaveType); err == nil {
		if settings.RequiredRemark && req.Remark == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "กรุณาระบุหมายเหตุ"})
			return
		}
		if settings.RequestNeedSignature {
			if _, sigErr := c.FormFile("signature"); sigErr != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "กรุณาแนบลายเซ็น"})
				return
			}
		}
		if settings.RequiredEvidenceFile {
			form, formErr := c.MultipartForm()
			if formErr != nil || len(form.File["files"]) == 0 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "กรุณาแนบไฟล์หลักฐาน"})
				return
			}
		}
	}
	// ไม่มี config ให้เช็ค (err != nil) ถือว่าไม่บังคับอะไรเพิ่ม ปล่อยผ่านเหมือนเดิม

	// 🚩 ลาได้เฉพาะภายในปีงบประมาณปัจจุบันเท่านั้น (กันคำขอคร่อมวันตัดรอบ ซึ่งจะทำให้
	// หักโควตาลงปีเดียวทั้งก้อน และกันยื่นลาปีงบที่ยังไม่ได้ตั้งโควตา)
	if err := h.repo.ValidateLeaveWithinCurrentBudgetYear(req.DateFrom, req.DateTo); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// check ่ว่า overlap ไหม
	isOverlap, err := h.repo.CheckOverlappingLeave(
		userID, req.DateFrom, req.DateTo, req.FromDateMorning, req.ToDateMorning, 0)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "รูปแบบวันที่ไม่ถูกต้อง หรือระบบขัดข้อง", "details": err.Error()})
		return
	}
	if isOverlap {
		c.JSON(http.StatusConflict, gin.H{"error": "ไม่สามารถดำเนินการได้ เนื่องจากมีช่วงเวลาการลาซ้อนทับกับใบลาเดิมที่คุณเคยยื่นไปแล้ว"})
		return
	}

	// ==========================================
	// 🌟 3. จัดการไฟล์ลายเซ็น (Signature)
	// ==========================================
	var signaturePath *string
	sigFile, err := c.FormFile("signature")

	// ถ้ามีการแนบไฟล์ลายเซ็นมา
	if err == nil && sigFile != nil {
		uploadDir := "uploads/signatures/" + time.Now().Format("2006/01")
		os.MkdirAll(uploadDir, os.ModePerm)

		ext := filepath.Ext(sigFile.Filename)
		newSigName := uuid.New().String() + ext
		dst := filepath.Join(uploadDir, newSigName)

		if err := c.SaveUploadedFile(sigFile, dst); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "บันทึกไฟล์ลายเซ็นไม่สำเร็จ"})
			return
		}
		signaturePath = &dst // เก็บ Path ไว้ส่งให้ Database
	}

	// ==========================================
	// 💾 4. บันทึกข้อมูลใบลาลง DB (ส่ง signaturePath ไปด้วย)
	// ==========================================
	leaveID, err := h.repo.SaveLeaveRequest(userID, req, signaturePath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error", "details": err.Error()})
		return
	}

	// ==========================================
	// 📂 5. จัดการไฟล์แนบ (Files Array)
	// ==========================================
	form, err := c.MultipartForm()

	if err == nil && form != nil {
		files := form.File["files"]

		for _, file := range files {
			ext := filepath.Ext(file.Filename)
			newFileName := uuid.New().String() + ext

			// 🌟 1. ดึงชนิดไฟล์ (ตัดจุด . ออกให้เหลือแค่ pdf, jpg)
			fileType := strings.TrimPrefix(ext, ".")

			// 🌟 2. ดึงขนาดไฟล์จริง (ของแท้ 100% จาก multipart)
			fileSize := file.Size

			uploadDir := "uploads/leave_requests/" + time.Now().Format("2006/01")
			if err := os.MkdirAll(uploadDir, os.ModePerm); err != nil {
				continue
			}

			dst := filepath.Join(uploadDir, newFileName)

			if err := c.SaveUploadedFile(file, dst); err != nil {
				continue
			}

			// 🌟 3. อัปเดตการเรียกใช้ Repo โดยส่ง fileType และ fileSize พ่วงไปด้วย
			h.repo.SaveLeaveAttachment(leaveID, dst, file.Filename, fileType, fileSize)
		}
	}

	reqID := fmt.Sprintf("LEV%012d", leaveID)

	// แจ้งหัวหน้าว่ามีคำขอรออนุมัติ — พลาดก็ไม่ล้มคำขอที่บันทึกไปแล้ว
	if err := h.notifRepo.CreateRequestNotification("APPROVER_LEAVE", reqID); err != nil {
		log.Printf("⚠️ CreateLeaveRequest: แจ้งเตือนหัวหน้าไม่สำเร็จ (%s) — %v", reqID, err)
	}

	c.JSON(http.StatusOK, gin.H{
		// ใช้ fmt.Sprintf เพื่อเติม LEV และ 0 ให้ครบ 12 หลักตามสเปคเป๊ะๆ
		"request-id": reqID,
	})
}

// 1. Handler สำหรับ Get Pending
func (h *LeaveHandler) GetPendingLeaves(c *gin.Context) {
	userID := c.MustGet("user_id").(string)

	records, err := h.repo.GetPendingLeaves(userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	// 🌟 ตั้งค่า Timezone เป็นเวลาไทย
	loc, err := time.LoadLocation("Asia/Bangkok")
	if err != nil {
		loc = time.FixedZone("UTC+7", 7*60*60) // Fallback กรณีรันใน Container ที่ไม่มี tzdata
	}

	var pendingList []map[string]interface{}
	for _, r := range records {
		// 🌟 แปลงเวลาเป็น Local (ไทย)
		thaiTime := r.DateStart.In(loc)

		pendingList = append(pendingList, map[string]interface{}{
			"id":         fmt.Sprintf("LEV%012d", r.ID),
			"leave-type": r.LeaveType,
			// 🌟 เปลี่ยน Format เป็น +07:00
			"date-start": thaiTime.Format("2006-01-02T15:04:05.000+07:00"),
		})
	}
	if pendingList == nil {
		pendingList = []map[string]interface{}{}
	}

	c.JSON(http.StatusOK, gin.H{"pending": pendingList})
}

func (h *LeaveHandler) GetRecentLeaves(c *gin.Context) {
	userID := c.MustGet("user_id").(string)

	startDate := c.Query("startDate")
	endDate := c.Query("endDate")

	records, err := h.repo.GetRecentLeaves(userID, startDate, endDate)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	loc, err := time.LoadLocation("Asia/Bangkok")
	if err != nil {
		loc = time.FixedZone("UTC+7", 7*60*60)
	}

	var recentList []map[string]interface{}
	for _, r := range records {
		thaiTime := r.DateStart.In(loc)

		// 🚩 ตรรกะการกำหนด Status String
		finalStatus := r.Status
		if r.Status == "pending" {
			finalStatus = "overdue" // ถ้าหลุดมาจาก Query ข้างบนแล้วยังเป็น pending แปลว่ามัน overdue
		}

		recentList = append(recentList, map[string]interface{}{
			"id":         fmt.Sprintf("LEV%012d", r.ID),
			"leave-type": r.LeaveType,
			"date-start": thaiTime.Format("2006-01-02T15:04:05.000+07:00"),
			"status":     finalStatus, // ส่งค่า 'approved', 'rejected' หรือ 'overdue'
		})
	}

	if recentList == nil {
		recentList = []map[string]interface{}{}
	}

	c.JSON(http.StatusOK, gin.H{"recent": recentList})
}

// 3. Handler สำหรับ Get Filter Range
func (h *LeaveHandler) GetLeaveFilterRange(c *gin.Context) {
	userID := c.MustGet("user_id").(string)

	minDate, maxDate, err := h.repo.GetLeaveFilterRange(userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	// 🌟 ตั้งค่า Timezone เป็นเวลาไทย
	loc, err := time.LoadLocation("Asia/Bangkok")
	if err != nil {
		loc = time.FixedZone("UTC+7", 7*60*60)
	}

	// กรณีที่ยูสเซอร์คนนี้ไม่เคยยื่นใบลาเลย ให้ Default ส่งปีปัจจุบันไป
	if minDate == nil || maxDate == nil {
		now := time.Now().In(loc) // 🌟 อิงปีจากเวลาไทย
		start := time.Date(now.Year(), 1, 1, 0, 0, 0, 0, loc)
		end := time.Date(now.Year(), 12, 31, 23, 59, 59, 0, loc)

		c.JSON(http.StatusOK, gin.H{
			"start": start.Format("2006-01-02T15:04:05.000+07:00"),
			"end":   end.Format("2006-01-02T15:04:05.000+07:00"),
		})
		return
	}

	// 🌟 แปลงค่าจาก DB เป็นเวลาไทยก่อนส่งกลับ
	c.JSON(http.StatusOK, gin.H{
		"start": minDate.In(loc).Format("2006-01-02T15:04:05.000+07:00"),
		"end":   maxDate.In(loc).Format("2006-01-02T15:04:05.000+07:00"),
	})
}

func (h *LeaveHandler) GetLeaveDetail(c *gin.Context) {
    userID := c.MustGet("user_id").(string)

    reqIDStr := c.Query("request-id")
    if len(reqIDStr) <= 3 || reqIDStr[:3] != "LEV" {
        c.JSON(http.StatusBadRequest, gin.H{"error": "รูปแบบ ID ไม่ถูกต้อง"})
        return
    }

    leaveID, err := strconv.Atoi(reqIDStr[3:])
    if err != nil {
        c.JSON(http.StatusBadRequest, gin.H{"error": "ID ใบลาไม่ถูกต้อง"})
        return
    }

    detail, attachments, err := h.repo.GetLeaveDetail(userID, leaveID)
    if err != nil {
        c.JSON(http.StatusNotFound, gin.H{"error": "ไม่พบข้อมูลใบลา"})
        return
    }

    loc, err := time.LoadLocation("Asia/Bangkok")
    if err != nil {
        loc = time.FixedZone("UTC+7", 7*60*60)
    }

    // 🌟 ตรรกะเช็คสถานะ overdue (เช็คด้วยว่าอนุญาตให้ลาย้อนหลังไหม) — ใช้ helper กลาง repository.IsLeaveOverdue
    finalStatus := detail.Status
    if repository.IsLeaveOverdue(detail.Status, detail.DateFrom, detail.AllowRetroactive) {
        finalStatus = "overdue"
    }

    // 🌟 กันเหนียวเรื่อง URL (พยายามดึงจาก .env ก่อน ถ้าไม่มีค่อยใช้ c.Request.Host)
    baseURL := os.Getenv("SERVER_URL")
    if baseURL == "" {
        scheme := "http"
        if c.Request.TLS != nil {
            scheme = "https"
        }
        baseURL = fmt.Sprintf("%s://%s/", scheme, c.Request.Host)
    }

    // 🚩 (2026-08-26) ทางที่มาจาก c.Request.Host ข้างบนใส่ / ปิดท้ายให้แล้ว แต่ทาง
    // SERVER_URL ไม่ได้ใส่ — และ .env จริงตั้งเป็น "http://localhost:3000" (ไม่มี /)
    // พอเอาไปต่อกับ path ที่ถูกตัด / หน้าออกแล้ว จึงได้ URL พังคาตา:
    //   http://localhost:3000uploads/leave_requests/2026/08/xxx.png
    // ผลคือ "ไฟล์ที่แนบมา" ในคำขอลาโหลดไม่ได้เลยทุกครั้งที่ตั้ง SERVER_URL ไว้
    // (อีก 3 ที่ที่ประกอบ URL แบบเดียวกันไม่เจอปัญหานี้ เพราะ normalize กันไว้แล้ว)
    if !strings.HasSuffix(baseURL, "/") {
        baseURL += "/"
    }

    var evidenceFiles []map[string]interface{}
    for _, att := range attachments {
        // 🌟 แก้ไข Path: เปลี่ยน Backslash (\) เป็น Forward Slash (/) ให้เว็บอ่านได้
        fixedPath := strings.ReplaceAll(att.FilePath, "\\", "/")
        if strings.HasPrefix(fixedPath, "/") {
            fixedPath = fixedPath[1:] // ลบ slash ตัวหน้าสุดออกถ้ามี
        }

        evidenceFiles = append(evidenceFiles, map[string]interface{}{
            "file-name": att.OriginalName,
            "file-url":  baseURL + fixedPath, // 🌟 ใช้ Path ที่แก้แล้ว
            "file-type": att.FileType,
            "file-size": att.FileSize,
        })
    }
    if evidenceFiles == nil {
        evidenceFiles = []map[string]interface{}{}
    }

    var approverName interface{} = ""
    if detail.Approver != nil {
        approverName = *detail.Approver
    }

    var approveReason interface{} = ""
    if detail.ApproveReason != nil {
        approveReason = *detail.ApproveReason
    }

    var approveRole interface{} = ""
    if detail.ApproveRole != nil {
        approveRole = *detail.ApproveRole
    }

    approveDetail := map[string]interface{}{
        "status":       finalStatus,
        "approve-role": approveRole,
        "approver":     approverName,
        "reason":       approveReason,
        "approve-date": nil,
    }

    if detail.ApproveDate != nil && !detail.ApproveDate.IsZero() {
        // 🌟 เอา RFC3339 ออก เพื่อไม่ให้ Frontend ตีความ Timezone ผิด
        approveDetail["approve-date"] = detail.ApproveDate.In(loc).Format("2006-01-02T15:04:05")
    }

    response := gin.H{
        "request-detail": map[string]interface{}{
            "leave-type":        detail.LeaveType,
            // 🌟 เอา RFC3339 ออกเหมือนกัน ส่งไปเป็นเลขตรงๆ Frontend จับโชว์ได้เลย
            "date-from":         detail.DateFrom.In(loc).Format("2006-01-02T15:04:05"),
            "date-to":           detail.DateTo.In(loc).Format("2006-01-02T15:04:05"),
            "from-date-morning": detail.FromDateMorning,
            "to-date-morning":   detail.ToDateMorning,
            "remark":            detail.Remark,
            "evidence-files":    evidenceFiles,
            "request-date":      detail.CreatedAt.In(loc).Format("2006-01-02T15:04:05"),
        },
        "approve-detail": approveDetail,
    }

    c.JSON(http.StatusOK, response)
}

func (h *LeaveHandler) GetLeaveInfo(c *gin.Context) {
	// 1. รับ UserID จาก Context (JWT Token)
	userID := c.MustGet("user_id").(string)

	// 2. รับค่าประเภทการลาจาก Query (เช่น ?leave-type=sick)
	leaveType := c.Query("leave-type")
	if leaveType == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "กรุณาระบุ leave-type"})
		return
	}

	// 3. เรียกใช้งาน Repository เพื่อดึงโควต้าของปีงบปัจจุบัน
	used, max, err := h.repo.GetLeaveBalanceInfo(userID, leaveType)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}

	// 4. จำนวนวันของคำขอที่ยังรออนุมัติ (ยังไม่ถูกหักออกจาก days_used)
	pending, pErr := h.repo.GetPendingLeaveDays(userID, leaveType)
	if pErr != nil {
		pending = 0 // ดึงไม่ได้ก็ไม่ควรทำให้ทั้ง endpoint พัง
	}

	// 5. ส่งข้อมูลกลับ (ตัวเลข Float จะถูกแปลงเป็น JSON Number เช่น 10.5 และ 60)
	c.JSON(http.StatusOK, gin.H{
		"used":    used,
		"max":     max,
		"pending": pending,
	})
}

// CalculateLeaveDays: GET /api/leave_request/calculate_days
// ให้ frontend ถามจำนวนวันลาจริงของช่วงวันที่ (ตัดเสาร์-อาทิตย์/วันหยุด) แทนคำนวณเอง
func (h *LeaveHandler) CalculateLeaveDays(c *gin.Context) {
	days, err := h.repo.CalculateLeaveDaysFor(
		c.Query("date-from"),
		c.Query("date-to"),
		c.Query("from-date-morning") != "false",
		c.Query("to-date-morning") == "true",
	)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"days": days})
}

func (h *LeaveHandler) ResendLeaveRequest(c *gin.Context) {
	// 1. ดึง User ID
	userID := c.MustGet("user_id").(string)

	// รับค่าจาก Text Form
	reqIDStr := c.PostForm("request-id")
	remark := c.PostForm("remark")

	// 🌟 แก้ตรงนี้: เช็คทั้งแบบมีและไม่มี []
	oldFiles := c.PostFormArray("old-files")
	if len(oldFiles) == 0 {
		oldFiles = c.PostFormArray("old-files[]") // ดักเผื่อ Dio เติม [] มาให้
	}

	// ตัดคำว่า "LEV" ออกแล้วแปลงเป็นตัวเลข (เช่น LEV000000000012 -> 12)
	idStr := strings.TrimPrefix(reqIDStr, "LEV")
	leaveID, err := strconv.Atoi(idStr)
	if err != nil || leaveID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "รูปแบบ request-id ไม่ถูกต้อง"})
		return
	}

	// 🚩 (2026-08-26) เดิมด่านกันลาซ้อนทับอยู่แค่ใน CreateLeaveRequest ที่เดียว
	// ทั้งที่ resend ก็ปลุกใบลาจาก rejected กลับมาเป็น pending เหมือนกัน
	//
	// ช่องโหว่ที่เกิดขึ้นจริง: ใบเก่าโดนปฏิเสธ (rejected จึงไม่ถูกนับ) -> ยื่นใบใหม่
	// วันเดียวกันผ่านฉลุย -> แล้วย้อนกลับไปกด "ส่งคำขอใหม่" ที่ใบเก่าอีกที
	// สุดท้ายได้ใบ pending สองใบทับวันเดียวกัน
	//
	// resend ไม่ให้แก้วันที่ จึงต้องอ่านวันของใบเดิมมาเทียบ และกันไม่ให้ชนตัวเอง
	oldRange, err := h.repo.GetLeaveDateRange(userID, leaveID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "ไม่พบใบลาที่ต้องการส่งใหม่"})
		return
	}

	isOverlap, err := h.repo.CheckOverlappingLeave(
		userID,
		oldRange.DateFrom.Format(time.RFC3339),
		oldRange.DateTo.Format(time.RFC3339),
		oldRange.FromDateMorning, oldRange.ToDateMorning,
		leaveID,
	)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ระบบขัดข้อง", "details": err.Error()})
		return
	}
	if isOverlap {
		c.JSON(http.StatusConflict, gin.H{"error": "ไม่สามารถส่งคำขอนี้ใหม่ได้ เนื่องจากคุณได้ยื่นใบลาอื่นที่ทับช่วงเวลาเดียวกันไปแล้ว"})
		return
	}

	// ==========================================
	// 3. จัดการไฟล์ลายเซ็นใหม่ (ถ้ามีการส่งมาทับของเดิม)
	// ==========================================
	var signaturePath *string
	sigFile, err := c.FormFile("signature")
	if err == nil && sigFile != nil {
		uploadDir := "uploads/signatures/" + time.Now().Format("2006/01")
		os.MkdirAll(uploadDir, os.ModePerm)

		ext := filepath.Ext(sigFile.Filename)
		newSigName := uuid.New().String() + ext
		dst := filepath.Join(uploadDir, newSigName)

		if err := c.SaveUploadedFile(sigFile, dst); err == nil {
			signaturePath = &dst
		}
	}

	// ==========================================
	// 4. จัดการไฟล์แนบใหม่ (New Files)
	// ==========================================
	form, err := c.MultipartForm()
	var newAttachments []repository.NewAttachment

	if err == nil && form != nil {
		files := form.File["files"]
		for _, file := range files {
			ext := filepath.Ext(file.Filename)
			newFileName := uuid.New().String() + ext
			fileType := strings.TrimPrefix(ext, ".")

			uploadDir := "uploads/leave_requests/" + time.Now().Format("2006/01")
			os.MkdirAll(uploadDir, os.ModePerm)
			dst := filepath.Join(uploadDir, newFileName)

			if err := c.SaveUploadedFile(file, dst); err == nil {
				newAttachments = append(newAttachments, repository.NewAttachment{
					FilePath:     dst,
					OriginalName: file.Filename,
					FileType:     fileType,
					FileSize:     file.Size,
				})
			}
		}
	}

	// ==========================================
	// 5. ส่งให้ Repository บันทึกข้อมูล
	// ==========================================
	if err := h.repo.ResendLeaveRequest(userID, leaveID, remark, oldFiles, signaturePath, newAttachments); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "ไม่สามารถอัปเดตข้อมูลใบลาได้", "details": err.Error()})
		return
	}

	// ใบกลับไปเป็น pending แล้ว หัวหน้าต้องรู้อีกรอบ
	if err := h.notifRepo.CreateRequestNotification("APPROVER_LEAVE", reqIDStr); err != nil {
		log.Printf("⚠️ ResendLeaveRequest: แจ้งเตือนหัวหน้าไม่สำเร็จ (%s) — %v", reqIDStr, err)
	}

	// ส่ง 200 OK กลับไป
	c.JSON(http.StatusOK, gin.H{
		"message":    "ยื่นใบลาใหม่อีกครั้งสำเร็จ",
		"request-id": reqIDStr,
	})
}

func (h *LeaveHandler) CancelLeaveRequest(c *gin.Context) {
    // 1. ดึง User ID
    userID := c.MustGet("user_id").(string)

    // 2. รับค่า Request ID (รองรับทั้ง JSON Body และ Form-Data)
    var req struct {
        RequestID string `json:"request-id" form:"request-id"`
    }
    
    if err := c.ShouldBind(&req); err != nil || req.RequestID == "" {
        c.JSON(http.StatusBadRequest, gin.H{"error": "ข้อมูลไม่ถูกต้อง หรือไม่ได้ส่ง request-id"})
        return
    }

    // 3. ตัดคำว่า "LEV" ออก
    idStr := strings.TrimPrefix(req.RequestID, "LEV")
    leaveID, err := strconv.Atoi(idStr)
    if err != nil || leaveID == 0 {
        c.JSON(http.StatusBadRequest, gin.H{"error": "รูปแบบ request-id ไม่ถูกต้อง"})
        return
    }

    // 4. ส่งให้ Repository เปลี่ยนสถานะ
    if err := h.repo.CancelLeaveRequest(userID, leaveID); err != nil {
        c.JSON(http.StatusInternalServerError, gin.H{"error": "ไม่สามารถยกเลิกใบลาได้", "details": err.Error()})
        return
    }

    // 5. ส่งผลลัพธ์สำเร็จ
    c.JSON(http.StatusOK, gin.H{
        "message": "ยกเลิกใบลาสำเร็จ", // เปลี่ยนข้อความให้ซอฟต์ลง
    })
}

// GetOccupiedLeaveDates คืนช่วงวันที่ผู้ใช้ลาไปแล้ว ให้ปฏิทินฝั่งแอปปิดวันตั้งแต่ต้นทาง
//
// 🚩 (2026-08-26) เดิมปฏิทินเลือกวันไหนก็ได้ ผู้ใช้กรอกครบ เซ็นชื่อ กดส่ง แล้วค่อย
// โดน 409 ตีกลับ — เสียเวลาเปล่าทั้งที่รู้ได้ตั้งแต่ต้น
//
// ตั้งใจคืน "ช่วง" ดิบๆ พร้อมธงครึ่งวัน ไม่ใช่ลิสต์วันที่แบนๆ เพราะฝั่งแอปต้องรู้ว่า
// วันนั้นเต็มวันหรือเหลือครึ่ง ถึงจะตัดสินได้ว่าควรปิดหรือปล่อยให้เลือก
func (h *LeaveHandler) GetOccupiedLeaveDates(c *gin.Context) {
	userID := c.MustGet("user_id").(string)

	ranges, err := h.repo.GetOccupiedLeaveRanges(userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "ดึงข้อมูลวันลาไม่สำเร็จ", "details": err.Error()})
		return
	}

	loc, _ := time.LoadLocation("Asia/Bangkok")
	out := make([]map[string]interface{}, 0, len(ranges))
	for _, r := range ranges {
		out = append(out, map[string]interface{}{
			"date-from":         r.DateFrom.In(loc).Format("2006-01-02"),
			"date-to":           r.DateTo.In(loc).Format("2006-01-02"),
			"from-date-morning": r.FromDateMorning,
			"to-date-morning":   r.ToDateMorning,
			"leave-type":        r.LeaveType,
			"status":            r.Status,
		})
	}

	c.JSON(http.StatusOK, gin.H{"data": out})
}
