package repository

import (
	"fmt"
	"testing"
)

// เทสกติกาการลงเวลาครบทุกเคสตามสเปก
//
//	เวลางาน                    08:30 - 16:30
//	ลาครึ่งบ่าย เลิกงาน          12:00
//	ลาครึ่งเช้า  เข้างาน          13:00
//
// 4 สถานะการลา x 3 ช่วงเวลา x 2 การกระทำ = 24 เคส

func specConfig() AttendanceTimeConfig {
	return AttendanceTimeConfig{
		CutoffTime:        TimePairValue{Hour: 0, Minute: 0},
		CheckInTime:       TimePairValue{Hour: 8, Minute: 30},
		CheckOutTime:      TimePairValue{Hour: 16, Minute: 30},
		CheckInLeaveTime:  TimePairValue{Hour: 13, Minute: 0},
		CheckOutLeaveTime: TimePairValue{Hour: 12, Minute: 0},
	}
}

func hhmm(h, m int) int { return h*60 + m }

type ruleCase struct {
	name        string
	shape       LeaveShape
	kind        string
	nowMin      int
	hasCheckIn  bool
	hasCheckOut bool
	wantAllowed bool
}

func TestAttendanceRulesFullMatrix(t *testing.T) {
	cfg := specConfig()

	cases := []ruleCase{
		// ─── ไม่ลา ทำงานปกติ ───────────────────────────────────────────
		{"ไม่ลา/เช็คอินก่อนเวลาเข้างาน 07:00", LeaveNone, "CHECK_IN", hhmm(7, 0), false, false, true},
		{"ไม่ลา/เช็คอินในเวลางาน 10:00", LeaveNone, "CHECK_IN", hhmm(10, 0), false, false, true},
		{"ไม่ลา/เช็คอินหลังเลิกงาน 17:00", LeaveNone, "CHECK_IN", hhmm(17, 0), false, false, false},
		{"ไม่ลา/เช็คเอาท์ก่อนเวลาเข้างาน 07:00", LeaveNone, "CHECK_OUT", hhmm(7, 0), false, false, false},
		{"ไม่ลา/เช็คเอาท์ในเวลางาน 10:00 (เช็คอินแล้ว)", LeaveNone, "CHECK_OUT", hhmm(10, 0), true, false, false},
		{"ไม่ลา/เช็คเอาท์หลังเลิกงาน 17:00 (เช็คอินแล้ว)", LeaveNone, "CHECK_OUT", hhmm(17, 0), true, false, true},

		// ─── ลาทั้งวัน — ทำอะไรไม่ได้เลย ───────────────────────────────
		{"ลาเต็มวัน/เช็คอิน 07:00", LeaveFullDay, "CHECK_IN", hhmm(7, 0), false, false, false},
		{"ลาเต็มวัน/เช็คอิน 10:00", LeaveFullDay, "CHECK_IN", hhmm(10, 0), false, false, false},
		{"ลาเต็มวัน/เช็คอิน 17:00", LeaveFullDay, "CHECK_IN", hhmm(17, 0), false, false, false},
		{"ลาเต็มวัน/เช็คเอาท์ 07:00", LeaveFullDay, "CHECK_OUT", hhmm(7, 0), false, false, false},
		{"ลาเต็มวัน/เช็คเอาท์ 10:00", LeaveFullDay, "CHECK_OUT", hhmm(10, 0), false, false, false},
		{"ลาเต็มวัน/เช็คเอาท์ 17:00", LeaveFullDay, "CHECK_OUT", hhmm(17, 0), false, false, false},

		// ─── ลาครึ่งเช้า — ทำงานบ่าย เลิก 16:30 ────────────────────────
		{"ลาครึ่งเช้า/เช็คอินก่อน 13:00 (12:00)", LeaveMorning, "CHECK_IN", hhmm(12, 0), false, false, true},
		{"ลาครึ่งเช้า/เช็คอินในเวลางาน 14:00", LeaveMorning, "CHECK_IN", hhmm(14, 0), false, false, true},
		{"ลาครึ่งเช้า/เช็คอินหลัง 16:30 (17:00)", LeaveMorning, "CHECK_IN", hhmm(17, 0), false, false, false},
		{"ลาครึ่งเช้า/เช็คเอาท์ก่อน 13:00 (12:00)", LeaveMorning, "CHECK_OUT", hhmm(12, 0), false, false, false},
		{"ลาครึ่งเช้า/เช็คเอาท์ในเวลางาน 14:00 (เช็คอินแล้ว)", LeaveMorning, "CHECK_OUT", hhmm(14, 0), true, false, false},
		{"ลาครึ่งเช้า/เช็คเอาท์หลัง 16:30 (17:00, เช็คอินแล้ว)", LeaveMorning, "CHECK_OUT", hhmm(17, 0), true, false, true},

		// ─── ลาครึ่งบ่าย — ทำงานเช้า เลิก 12:00 ────────────────────────
		{"ลาครึ่งบ่าย/เช็คอินก่อน 08:30 (07:00)", LeaveAfternoon, "CHECK_IN", hhmm(7, 0), false, false, true},
		{"ลาครึ่งบ่าย/เช็คอินในเวลางาน 10:00", LeaveAfternoon, "CHECK_IN", hhmm(10, 0), false, false, true},
		{"ลาครึ่งบ่าย/เช็คอินหลัง 12:00 (13:00)", LeaveAfternoon, "CHECK_IN", hhmm(13, 0), false, false, false},
		{"ลาครึ่งบ่าย/เช็คเอาท์ก่อน 08:30 (07:00)", LeaveAfternoon, "CHECK_OUT", hhmm(7, 0), false, false, false},
		{"ลาครึ่งบ่าย/เช็คเอาท์ในเวลางาน 10:00 (เช็คอินแล้ว)", LeaveAfternoon, "CHECK_OUT", hhmm(10, 0), true, false, false},
		{"ลาครึ่งบ่าย/เช็คเอาท์หลัง 12:00 (13:00, เช็คอินแล้ว)", LeaveAfternoon, "CHECK_OUT", hhmm(13, 0), true, false, true},
	}

	if len(cases) != 24 {
		t.Fatalf("สเปกมี 24 เคส แต่เขียนไว้ %d", len(cases))
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := decideAttendance(cfg, c.shape, false, false, c.kind, c.nowMin,
				c.hasCheckIn, c.hasCheckOut)
			got := err == nil
			if got != c.wantAllowed {
				t.Errorf("ควร %s แต่ได้ %s (%v)",
					allowWord(c.wantAllowed), allowWord(got), err)
			}
		})
	}
}

func allowWord(ok bool) string {
	if ok {
		return "ทำได้"
	}
	return "ทำไม่ได้"
}

// เคสที่ไม่ได้อยู่ในตารางสเปกแต่ต้องกันไว้ด้วย
func TestAttendanceRulesEdgeCases(t *testing.T) {
	cfg := specConfig()

	t.Run("เช็คอินซ้ำวันเดิมไม่ได้", func(t *testing.T) {
		if err := decideAttendance(cfg, LeaveNone, false, false, "CHECK_IN",
			hhmm(10, 0), true, false); err == nil {
			t.Error("ควรถูกปฏิเสธ")
		}
	})

	t.Run("เช็คเอาท์ซ้ำไม่ได้", func(t *testing.T) {
		if err := decideAttendance(cfg, LeaveNone, false, false, "CHECK_OUT",
			hhmm(17, 0), true, true); err == nil {
			t.Error("ควรถูกปฏิเสธ")
		}
	})

	t.Run("เสาร์อาทิตย์ลงเวลาไม่ได้", func(t *testing.T) {
		if err := decideAttendance(cfg, LeaveNone, true, false, "CHECK_IN",
			hhmm(10, 0), false, false); err == nil {
			t.Error("ควรถูกปฏิเสธ")
		}
	})

	t.Run("วันหยุดองค์กรลงเวลาไม่ได้", func(t *testing.T) {
		if err := decideAttendance(cfg, LeaveNone, false, true, "CHECK_IN",
			hhmm(10, 0), false, false); err == nil {
			t.Error("ควรถูกปฏิเสธ")
		}
	})

	t.Run("ตรงเวลาเลิกงานพอดี — เช็คอินไม่ได้ เช็คเอาท์ได้", func(t *testing.T) {
		if err := decideAttendance(cfg, LeaveNone, false, false, "CHECK_IN",
			hhmm(16, 30), false, false); err == nil {
			t.Error("16:30 ตรงเวลาเลิกงาน ไม่ควรเช็คอินได้")
		}
		if err := decideAttendance(cfg, LeaveNone, false, false, "CHECK_OUT",
			hhmm(16, 30), true, false); err != nil {
			t.Errorf("16:30 ตรงเวลาเลิกงาน ควรเช็คเอาท์ได้ แต่ได้ %v", err)
		}
	})

	t.Run("ประเภทแปลกปลอมถูกปฏิเสธ", func(t *testing.T) {
		if err := decideAttendance(cfg, LeaveNone, false, false, "__probe__",
			hhmm(10, 0), false, false); err == nil {
			t.Error("ควรถูกปฏิเสธ")
		}
	})

	t.Run("เวลาเลิกงานเปลี่ยนตาม config", func(t *testing.T) {
		late := specConfig()
		late.CheckOutTime = TimePairValue{Hour: 18, Minute: 0}
		if err := decideAttendance(late, LeaveNone, false, false, "CHECK_OUT",
			hhmm(17, 0), true, false); err == nil {
			t.Error("ตั้งเลิกงาน 18:00 แล้ว 17:00 ยังไม่ควรเช็คเอาท์ได้")
		}
		if err := decideAttendance(late, LeaveNone, false, false, "CHECK_IN",
			hhmm(17, 0), false, false); err != nil {
			t.Errorf("ตั้งเลิกงาน 18:00 แล้ว 17:00 ควรเช็คอินได้ แต่ได้ %v", err)
		}
	})
}

// พิมพ์ตารางผลลัพธ์ให้อ่านเทียบกับสเปกได้ด้วยตา
func TestPrintMatrix(t *testing.T) {
	cfg := specConfig()
	shapes := []struct {
		name  string
		shape LeaveShape
	}{
		{"ไม่ลา", LeaveNone},
		{"ลาเต็มวัน", LeaveFullDay},
		{"ลาครึ่งเช้า", LeaveMorning},
		{"ลาครึ่งบ่าย", LeaveAfternoon},
	}
	slots := []struct {
		name string
		min  int
	}{
		{"07:00", hhmm(7, 0)},
		{"10:00", hhmm(10, 0)},
		{"12:00", hhmm(12, 0)},
		{"14:00", hhmm(14, 0)},
		{"17:00", hhmm(17, 0)},
	}

	fmt.Println("\nสถานะ        เวลา   เช็คอิน   เช็คเอาท์(เช็คอินแล้ว)")
	for _, s := range shapes {
		for _, sl := range slots {
			in := decideAttendance(cfg, s.shape, false, false, "CHECK_IN", sl.min, false, false)
			out := decideAttendance(cfg, s.shape, false, false, "CHECK_OUT", sl.min, true, false)
			fmt.Printf("%-12s %s   %-8s %s\n", s.name, sl.name,
				allowWord(in == nil), allowWord(out == nil))
		}
	}
}
