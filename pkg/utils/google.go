package utils

import (
	"context"
	"encoding/json" // เพิ่มตัวนี้สำหรับ json.NewDecoder
	"errors"
	"fmt"
	"io"
	"net/http" // เพิ่มตัวนี้สำหรับ http.Get
	"os"

	"google.golang.org/api/idtoken"
)

type GoogleUser struct {
	Email string
	Name  string
	Picture string
}

// VerifyGoogleToken: verify ผ่าน Google ID token (ปัจจุบันไม่มีจุดไหนในแอปเรียกใช้ฟังก์ชันนี้ —
// login flow จริงใช้ VerifyGoogleAccessToken ด้านล่าง เก็บไว้เผื่ออนาคตอยากเปลี่ยนมาใช้ id token แทน)
func VerifyGoogleToken(idToken string) (*GoogleUser, error) {
	// GoogleClientID อ่านจาก env แทนการ hardcode ในซอร์ส (ตั้งค่าใน .env: GOOGLE_CLIENT_ID)
	clientID := os.Getenv("GOOGLE_CLIENT_ID")
	if clientID == "" {
		return nil, errors.New("GOOGLE_CLIENT_ID is not set")
	}

	// 1. ตรวจสอบ Token กับ Google API
	// idtoken.Validate จะเช็ก Signature, Expiration และ Audience (ClientID) ให้เสร็จสรรพ
	payload, err := idtoken.Validate(context.Background(), idToken, clientID)
	if err != nil {
		return nil, err
	}

	// 2. ดึงข้อมูลจาก Payload (Claims)
	// ข้อมูลในนี้คือสิ่งที่ Google ยืนยันมาแล้วว่าจริง
	user := &GoogleUser{
		Email:   payload.Claims["email"].(string),
		Name:    payload.Claims["name"].(string),
		Picture: payload.Claims["picture"].(string),
	}

	return user, nil
}

func VerifyGoogleAccessToken(accessToken string) (*GoogleUser, error) {
    resp, err := http.Get("https://www.googleapis.com/oauth2/v3/userinfo?access_token=" + accessToken)
    if err != nil {
        return nil, err
    }
    defer resp.Body.Close()

    // 🚩 เช็ค status code ก่อนเสมอ — ถ้า Google ปฏิเสธ token (หมดอายุ/ไม่ valid/ผิด scope ฯลฯ)
    // จะตอบ error body เช่น {"error":"invalid_token",...} ซึ่งไม่มี field email/name/picture
    // ถ้าไม่เช็คตรงนี้ decode จะ "สำเร็จ" แต่ได้ email ว่างเปล่า แล้วโค้ดฝั่งเรียกจะเข้าใจผิดว่า
    // เป็น "User not registered" ทั้งที่จริงคือ verify token กับ Google ไม่ผ่าน
    if resp.StatusCode != http.StatusOK {
        body, _ := io.ReadAll(resp.Body)
        return nil, fmt.Errorf("google userinfo verification failed (status %d): %s", resp.StatusCode, string(body))
    }

    // 1. แก้ตรงนี้: เพิ่ม Picture ในโครงสร้างรับข้อมูลจาก Google
    var res struct {
        Email   string `json:"email"`
        Name    string `json:"name"`
        Picture string `json:"picture"` // <--- Google ส่งมาใน key ชื่อ "picture"
    }

    if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
        return nil, err
    }

    if res.Email == "" {
        return nil, errors.New("google userinfo response did not include an email")
    }

    // 2. แก้ตรงนี้: ส่งค่า Picture เข้าไปใน GoogleUser struct
    return &GoogleUser{
        Email:   res.Email,
        Name:    res.Name,
        Picture: res.Picture, // <--- ตอนนี้ค่าจะไม่ว่างแล้ว!
    }, nil
}