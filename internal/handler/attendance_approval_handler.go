package handler

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"my-app/internal/repository" // เปลี่ยนชื่อ package เป็นของโปรเจกต์คุณ
)

type AttendanceApprovalHandler struct {
	repo      *repository.AttendanceApprovalRepo
	notifRepo *repository.NotificationRepo
}

func NewAttendanceApprovalHandler(repo *repository.AttendanceApprovalRepo, notifRepo *repository.NotificationRepo) *AttendanceApprovalHandler {
	return &AttendanceApprovalHandler{repo: repo, notifRepo: notifRepo}
}

func (h *AttendanceApprovalHandler) GetPending(c *gin.Context) {
	managerID := c.GetString("user_id")
	res, err := h.repo.GetPending(managerID)
	if err != nil { c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()}); return }
	c.JSON(http.StatusOK, gin.H{"pending": res}) // JSON ตาม Mock ของคุณ
}

func (h *AttendanceApprovalHandler) GetRecent(c *gin.Context) {
	managerID := c.GetString("user_id")
	res, err := h.repo.GetRecent(managerID, c.Query("startDate"), c.Query("endDate"))
	if err != nil { c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()}); return }
	c.JSON(http.StatusOK, gin.H{"recent": res})
}

func (h *AttendanceApprovalHandler) GetFilterRange(c *gin.Context) {
	managerID := c.GetString("user_id")
	res, err := h.repo.GetFilterRange(managerID)
	if err != nil { c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()}); return }
	c.JSON(http.StatusOK, gin.H{"data": res})
}

func (h *AttendanceApprovalHandler) GetDetail(c *gin.Context) {
    managerID := c.GetString("user_id")
    reqIDStr := c.Query("request-id")
    reqIDStr = strings.TrimLeft(strings.TrimPrefix(reqIDStr, "REQ"), "0")
    reqID, _ := strconv.Atoi(reqIDStr)

    // 🌟 ดึง URL อัตโนมัติ (ได้ผลลัพธ์เช่น http://mc-developcraft.net/ หรือ http://localhost:3000/)
    scheme := "http"
    if c.Request.TLS != nil {
        scheme = "https"
    }
    baseURL := scheme + "://" + c.Request.Host + "/"

    // 🌟 ส่ง baseURL ไปให้ Repo
    res, err := h.repo.GetRequestDetail(managerID, reqID, baseURL)
    if err != nil {
        if errors.Is(err, repository.ErrNoPermission) {
            c.JSON(http.StatusForbidden, gin.H{"error": "You don't have permission to view this request"})
            return
        }
        c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
        return
    }
    c.JSON(http.StatusOK, gin.H{"data": res})
}

func (h *AttendanceApprovalHandler) ApproveReject(c *gin.Context) {
	managerID := c.GetString("user_id")
	reqIDStr := c.Param("id")
	fullReqID := reqIDStr
	reqIDStr = strings.TrimLeft(strings.TrimPrefix(reqIDStr, "REQ"), "0")
	reqID, _ := strconv.Atoi(reqIDStr)

	status := c.PostForm("status")
	reason := c.PostForm("reason")

	// 🚩 (2026-08-28) ตรวจ status เหมือนฝั่งใบลา — เดิมรับค่าอะไรก็ได้แล้วเขียนลงฐาน
	// (ดูเหตุผลเต็มใน leave_approval_handler.go)
	if status != "approved" && status != "rejected" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "status must be either 'approved' or 'rejected'"})
		return
	}

	var signaturePath string
	file, err := c.FormFile("signature-approval")

	// 🚩 (2026-09-01) บังคับ approve-need-signature ที่ backend ด้วย — เดิมเช็คแค่ใน
	// แอป (attendance_detail_popup.dart) ยิง API ตรงโดยไม่แนบลายเซ็นก็อนุมัติผ่าน
	// รูปแบบเดียวกับ request-need-signature ที่ปิดช่องไปแล้วตอนสร้างคำขอ
	if h.repo.ApproveSignatureRequired() && err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "กรุณาแนบลายเซ็นผู้อนุมัติ"})
		return
	}
	// อ่าน config ไม่ได้ = ไม่บังคับเพิ่ม ปล่อยผ่านเหมือนเดิม (แนวเดียวกับจุดอื่น)

	if err == nil {
		now := time.Now()
		uploadDir := fmt.Sprintf("uploads/signatures/%04d/%02d", now.Year(), now.Month())
		os.MkdirAll(uploadDir, os.ModePerm)
		signaturePath = filepath.Join(uploadDir, uuid.New().String()+filepath.Ext(file.Filename))
		c.SaveUploadedFile(file, signaturePath)
	}

	err = h.repo.ApproveRejectRequest(managerID, reqID, status, reason, signaturePath)
	if err != nil {
		if errors.Is(err, repository.ErrNoPermission) {
			c.JSON(http.StatusForbidden, gin.H{"error": "You don't have permission to approve/reject this request"})
			return
		}
		if errors.Is(err, repository.ErrAlreadyDecided) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 🌟 ส่ง Notification
	_ = h.notifRepo.CreateResponseNotification(managerID, "ATTENDANCE_REQUEST", fullReqID, strings.ToUpper(status))

	c.JSON(http.StatusOK, gin.H{"message": "success"})
}