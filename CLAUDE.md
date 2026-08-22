# Attendance-System-Backend

REST API สำหรับระบบเช็คชื่อ/ลางาน (KU). Go + Gin + GORM + PostgreSQL. Google OAuth login → JWT.

## Stack
- Gin (ตัว `go.mod` list `gofiber/fiber/v2` เป็น direct dependency แต่**ไม่ได้ใช้เลยในโค้ด** — เศษจาก copy-paste, ทั้งแอปใช้ Gin ล้วน)
- GORM + `gorm.io/driver/postgres`
- `golang-jwt/jwt/v5` (HS256, 24h expiry)
- `robfig/cron/v3` — sync วันหยุดจาก BOT API ทุกวันที่ 1 ของเดือน
- ไม่มี migration tool — schema เปลี่ยนโดยแก้ `init_db.sql` (เป็น pg_dump เต็ม ทั้ง schema+seed data) แล้วรัน fresh container

## โครงสร้าง
```
cmd/api/main.go          — entrypoint, manual DI, route registration ทั้งหมดอยู่ที่นี่
internal/entity/         — struct หลักไม่กี่ตัว (User, Role, Attendance, SystemConfig+payload types)
internal/repository/     — data access, ส่วนใหญ่นิยาม struct เฉพาะกิจเอง (model.go, user_types.go) แทนที่จะใช้ entity
internal/handler/        — HTTP handler, 1:1 กับ repo
internal/middleware/     — JWTMiddleware (ใช้งานจริง), RBAC middleware (มีแต่ยังไม่ได้ wire ใช้ — ดู "รู้ไว้ก่อนแก้")
pkg/utils/                — jwt.go, google.go (OAuth verify)
```

**Repo pattern**: `XxxRepo struct{ db *gorm.DB }` + `NewXxxRepo(db)` ต่อไฟล์ ยกเว้น `UserRepo` เป็น god-object (รวม attendance/leave/attendance-request/user/role/signature ของ "ตัวเอง" ทั้งหมด กระจายอยู่หลายไฟล์แต่ package เดียว `repository`). ฟีเจอร์ใหม่ที่เป็น "ข้อมูลของ user ที่ login เอง" มักถูกเพิ่มเข้า `UserRepo`; ฟีเจอร์ที่เป็น "manager ดูของลูกน้อง" แยก repo ใหม่ (ดู `PersonnelRepo`)

**DI**: manual ทั้งหมดใน `main.go` — `repository.NewX(db)` → `handler.NewX(repo)` → route group ใหม่

**Error handling**: ไม่มี centralized error type/middleware, handler คืน `c.JSON(code, gin.H{"error": ...})` เอง. Error message ปนไทย/อังกฤษ. **Response shape ไม่คงที่ต่อ endpoint** (`{"data":...}` / bare array / `{"pending":[...]}` / nested ซ้อน) — ก่อนทำ endpoint ใหม่ ดู endpoint ข้างเคียงที่ frontend เรียกอยู่แล้วว่า shape ไหน

## Data model (ดู `init_db.sql` สำหรับ schema เต็ม)
- `users` / `user_info` — ต้องถูก provision ไว้ก่อน (ไม่มี self-register), login ด้วย email match
- `role` (`role_type`: มีแค่ `admin`/`main` ที่โค้ดเช็คจริง) / `user_roles` (M2M) / `subordinate_manager_roles` — org-chart: ใครมี role นี้ = หัวหน้าของใคร
- `attendance` (PK: user_id+date) / `attendance_requests`+`attendance_approvals` (คำขอแก้เวลา)
- `leave_types` — **6 ประเภทถูก hardcode ในโค้ด Go หลายจุด** ไม่ query จาก DB แบบ dynamic, เพิ่มประเภทใหม่ต้องแก้โค้ดหลายที่
- `leave_requests`+`leave_approvals`, `leave_balances` (โควต้าต่อ user/type/ปีงบประมาณ)
- `system_configs` (JSONB k/v: `budget_year`, `attendance_time`, `attendance_request`, `leave_config`)
- `company_holidays` — sync จาก BOT API, `ON CONFLICT (holiday_date) DO UPDATE` (description/year), ไม่มี delete
- status columns เป็น free-text varchar ไม่มี DB CHECK constraint (`pending`/`approved`/`rejected`/`canceled`, บวก `"overdue"` ที่คำนวณตอน query ไม่ได้ persist)

## Auth flow
`POST /auth/google` รับ Google **access token** (ไม่ใช่ id token) → `VerifyGoogleAccessToken` (`pkg/utils/google.go`) ยิงตรงไป `googleapis.com/oauth2/v3/userinfo` → เอา email ไป match `user_info` → ออก JWT ฝัง roles (`role_type`) ไว้ใน claims → เก็บใน `JWTMiddleware` context เป็น `user_id`/`user_roles`

## รู้ไว้ก่อนแก้ (ปัญหาที่พบและสถานะ ณ 2026-08-12)

**Security — สำคัญสุด**
1. ~~RBAC middleware ไม่ได้ wire ใช้จริง~~ — **แก้แล้ว (2026-08-12)**: `/system/user_management/*` และ `/system/role_management/*` ต้องผ่าน `RequireHR()` (admin หรือ role_type='hr'), `/system/config/*` แยกเป็น GET เปิดให้ authenticated user ทุกคน (frontend ทุก role ต้องอ่าน config ตอน login) ส่วน PUT ต้อง `RequireAdmin()` เท่านั้น. เพิ่มกฎเสริม: HR สร้าง/แก้/ลบ role ได้เฉพาะ role_type ที่ไม่ใช่ `admin`/`hr` (เช็คใน `isAdminCaller`/`restrictedRoleType`, `internal/handler/user_handler.go` — ใช้ใน `CreateRoleHandler`/`UpdateRoleWithMembersHandler`/`DeleteRoleHandler` ครบทั้ง 3 endpoint แล้ว, ทดสอบ HR token ลบ role admin → 403)
2. ~~Approve/reject ไม่เช็คสิทธิ์คนกด~~ — **แก้แล้ว (2026-08-12)**: ทั้ง `LeaveApprovalRepo.ApproveRejectRequest` และ `AttendanceApprovalRepo.ApproveRejectRequest` เพิ่มเมธอด `canApprove(managerID, targetUserID)` (ต้องเป็น admin หรือหัวหน้าที่มี role_type=`main` เท่านั้น ตาม `subordinate_manager_roles`, **ห้าม self-approve เสมอแม้เป็น admin**) เรียกก่อน mutate ทุกครั้ง คืน sentinel `repository.ErrNoPermission` แล้ว handler map เป็น 403 (เดิมตอบ 500 รวมทุก error). ทดสอบแล้วด้วย token จริง: self-approve → 403 ยืนยันถูกต้อง. `AttendanceApprovalRepo.GetRequestDetail` เดิมไม่มี permission check เลยก็แก้ไปพร้อมกันแล้ว (ดูข้อ 7)
3. ~~Secret ฝังในซอร์ส~~ — **แก้แล้ว (2026-08-12)**: ย้ายทั้ง 3 ตัวเข้า env แล้ว — `JWT_SECRET` (ไม่มี fallback แล้ว, `main.go` เช็ค fail-fast ตอน startup เหมือน `DB_DSN`), `GOOGLE_CLIENT_ID` (อ่านใน `VerifyGoogleToken` ซึ่งเป็นโค้ดที่ยังไม่ถูกเรียกใช้จริงอยู่ดี), `BOT_API_TOKEN` (อ่านใน `FetchAndSyncHolidays`, ถ้าไม่ตั้งจะ log แล้ว skip sync ไม่ crash ทั้ง server). ดู `.env.example` สำหรับตัวแปรที่ต้องตั้ง. **หมายเหตุ**: ค่าจริงที่เคย hardcode ไว้ (BOT token, Google Client ID) ยังใช้อยู่ใน `.env` local เพื่อไม่ให้ฟีเจอร์พัง แต่เนื่องจากเคยอยู่ในซอร์สโค้ด (และอาจอยู่ใน git history) **แนะนำให้ไป rotate BOT_API_TOKEN ที่ portal ของ BOT จริงๆ** (Google Client ID ไม่ใช่ความลับในความหมาย OAuth2 public client เลยความเสี่ยงต่ำกว่า)

**Bug ที่ยืนยันจาก log จริง**
4. ~~`VerifyGoogleAccessToken` ไม่เช็ค `resp.StatusCode`~~ — **แก้แล้ว (2026-08-12)**: เพิ่มเช็ค `resp.StatusCode != 200` (return error พร้อม body จาก Google) และเช็ค `res.Email == ""` เป็น safety net อีกชั้น ก่อนหน้านี้ token หมดอายุ/ไม่ valid จะ decode ได้ email ว่างเปล่าแบบไม่ error แล้วเดินหน้าจนตอบ 401 "User not registered" ที่หลอกคนดู — ทดสอบแล้วด้วย token ปลอมจริง ตอนนี้ตอบ 401 "Invalid Google Access Token" พร้อม details จาก Google ("Invalid Credentials") แทน และไม่มี query `WHERE LOWER(email)=LOWER('')` เกิดขึ้นอีก

**Business logic ที่ไม่สอดคล้องกัน**
5. ~~`CalculateLeaveDays` ไม่หักวันหยุด/เสาร์-อาทิตย์~~ — **แก้แล้ว (2026-08-12)**: เปลี่ยน signature เป็น `CalculateLeaveDays(db *gorm.DB, from, to time.Time, fromAM, toAM bool)` วนวันแบบเดียวกับ `personnel_repo.go` (ข้าม Sat/Sun/`company_holidays`, หัก 0.5 เฉพาะวันแรก/วันสุดท้ายที่เป็นวันทำงานจริง). **มีผลเฉพาะคำขอใหม่ที่อนุมัติจากนี้ไป ไม่ recalculate `leave_balances` เก่า** (ตามที่ยืนยัน). ทดสอบ end-to-end จริงแล้ว: ลา ศุกร์-จันทร์ (คร่อมเสาร์-อาทิตย์) ได้ 1.5 วันถูกต้อง (ศุกร์เต็มวัน + จันทร์ครึ่งวัน)
5.1. **บั๊กที่เจอเพิ่มระหว่างทดสอบ (แก้แล้วเช่นกัน)**: `leave_approvals`/`attendance_approvals` ใน `init_db.sql` ไม่มีคอลัมน์ `signature_path` เลยตั้งแต่แรก ทั้งที่โค้ด `ApproveRejectRequest` ทั้งสองฝั่งเขียนค่านี้ทุกครั้ง **ทำให้ปุ่มอนุมัติ/ปฏิเสธ 500 ทุกครั้งที่กด** (bug นี้มีมาก่อนงานรอบนี้ ไม่เกี่ยวกับ RBAC/permission ที่แก้ไปก่อนหน้า) — เพิ่มคอลัมน์ `signature_path varchar(255)` (nullable) ให้ทั้ง DB จริงและ `init_db.sql` แล้ว
5.2. ~~`leave_balances.days_used` update เงียบเมื่อไม่มีแถว~~ — **แก้แล้ว (2026-08-12)**: เดิม `UpdateColumn` แบบมี `WHERE` ไม่ error ถ้าไม่เจอแถว (update 0 แถวเงียบๆ) ทำให้อนุมัติ "สำเร็จ" แต่โควต้าไม่ถูกตัดจริง — เปลี่ยนมาเช็ค `result.RowsAffected == 0` แล้ว return error ชัดเจน ("ไม่พบข้อมูลโควตาลาของพนักงานรายนี้ในปีงบประมาณปัจจุบัน กรุณาตั้งค่าโควตาก่อนอนุมัติ") **บล็อกการอนุมัติจนกว่าจะตั้งโควต้าให้ครบ** (ตามที่ยืนยัน — ไม่ auto-create แถวโควต้าให้). ทดสอบแล้ว: อนุมัติกรณีไม่มีโควต้า error ถูกต้อง และ transaction rollback สถานะกลับเป็น pending ไม่ค้างครึ่งๆ กลางๆ
6. ~~ตรรกะ "overdue" กระจาย copy หลายจุด~~ — **แก้แล้ว (2026-08-12)**: ที่จริงกระจายอยู่ 3 ไฟล์ (ไม่ใช่ 4 อย่างที่เข้าใจไว้ก่อนหน้า — `attendance_request_repo.go` ไม่มี logic นี้เลย, overdue มีแค่ฝั่ง leave เท่านั้น): `leave_handler.go`, `leave_approval_repo.go`, `personnel_repo.go`. รวม logic เป็น `repository.IsLeaveOverdue(status, dateFrom, allowRetroactive)` (pure function) + `repository.GetLeaveRetroactiveMap(db)` (ดึง `leave_config` มาเป็น map ครั้งเดียวสำหรับหน้า list จะได้ไม่ query ซ้ำทีละแถว) ใน `model.go`. **บั๊กจริงที่เจอ**: `personnel_repo.go` (มุมมองหัวหน้า) ไม่เคยเช็ค `allow-retroactive` เลย ทำให้ประเภทลาที่อนุญาตย้อนหลัง (เช่น "sick") ถูกตีตรา "overdue" ผิดๆ ในมุมมองหัวหน้า ทั้งที่มุมมองพนักงานเองแสดงถูกต้อง — ทดสอบยืนยันแล้วด้วยข้อมูลจริง (sick ค้าง pending ถูกต้อง, personal ที่ไม่อนุญาตย้อนหลังขึ้น overdue ถูกต้อง). 2 จุดที่เป็น SQL CASE ดิบใน `leave_repository.go`/`leave_approval_repo.go GetRecent` ปล่อยไว้เหมือนเดิม (ถูกต้องอยู่แล้ว ไม่คุ้มความเสี่ยงเปลี่ยนเป็น Go-side loop)
7. ~~`checkPermission` มี 2 เวอร์ชันไม่ตรงกัน~~ — **แก้แล้ว (2026-08-12)**: นโยบายที่ยืนยันแล้ว — **สิทธิ์ "ดูข้อมูล" (view) กับ "อนุมัติ" (approve) แยกกัน**: หัวหน้า role_type ไหนก็ได้ที่ถูกผูกใน `subordinate_manager_roles` (รวม "ตำแหน่งเพิ่มเติม" ที่ไม่ใช่ main/admin) **ดูข้อมูลลูกน้องได้ทั้งหมด** แต่ **อนุมัติ/ปฏิเสธได้เฉพาะ role_type=`main` หรือ admin เท่านั้น**. เลยมี 2 เมธอดแยกกันต่อ repo: `checkPermission` (view, ไม่จำกัด role_type — `PersonnelRepo`/`LeaveApprovalRepo`/`AttendanceApprovalRepo` ตอนนี้ใช้ logic เดียวกัน) กับ `canApprove` (approve, จำกัด role_type=`main`, ห้าม self เสมอ — ดูข้อ 2). ทดสอบแล้ว: คนแปลกหน้าไม่มีความสัมพันธ์เลย ดู attendance request ของคนอื่นไม่ได้อีกแล้ว (403, เดิมเปิดโล่ง 200 เสมอ), self-view ยังทำได้ปกติ
8. ~~ID format ไม่ตรงกัน~~ — **แก้แล้ว (2026-08-12)**: `attendance_request_handler.go` เปลี่ยนจาก `REQ%011d` เป็น `REQ%012d` ให้ตรงกับที่อื่น (parsing ใช้ `TrimPrefix`+`Atoi` ไม่ยึด fixed-length อยู่แล้ว เลยเป็นแค่ความสวยงาม ไม่ใช่บั๊กที่ทำให้พัง)

**ปีงบประมาณ (`budget_year` config)**
13. ~~`UpdateUserMaxLeave` hardcode `year: 2026` ตอน insert แถวใหม่ + WHERE ไม่กรอง year ตอน update~~ — **แก้แล้ว (2026-08-13)**: เปลี่ยนเป็นคำนวณ `GetBudgetYear(tx, time.Now())` แล้วใช้กรอง WHERE/insert เหมือนจุดอื่น (ก่อนแก้: พอผ่านวันตัดรอบปีงบถัดไป การแก้โควตาจะเข้าปีผิด/ทับข้อมูลปีอื่น). ตรวจแล้ว DB จริงไม่มีแถว `leave_balances.year IS NULL` เลย ไม่กระทบข้อมูลเก่า
14. ~~`leave_approval_repo.go` recompute `GetBudgetYear(tx, oldReq.DateFrom)` สดตอนอนุมัติ~~ — **แก้แล้ว (2026-08-13)**: ถ้า admin เปลี่ยน config วันตัดรอบปีงบระหว่างที่คำขอลาค้างอนุมัติอยู่ ปีงบของคำขอนั้นจะถูกตีความใหม่ผิดจากตอนยื่น (หาโควตาไม่เจอ/หักผิดปี) — เพิ่มคอลัมน์ `leave_requests.budget_year` (nullable) คำนวณครั้งเดียวตอน `SaveLeaveRequest` แล้ว "ล็อก" ค่าไว้ ตอนอนุมัติอ่านค่านี้แทน ไม่ recompute (fallback ไป `GetBudgetYear` เฉพาะ record เก่าก่อนมีคอลัมน์นี้). Backfill ข้อมูลเดิมใน DB จริงแล้ว, ทดสอบ end-to-end จริง (สร้างคำขอ→budget_year ถูกบันทึก→อนุมัติ→days_used หักถูกแถว) ผ่าน. **หมายเหตุ**: การแก้ config วันตัดรอบปีงบเองยังไม่มี warning/guard ใดๆ ในหน้า `SettingBudgetYear` — ยังเป็นความเสี่ยงที่ต้องระวังเวลาแก้ (แนะนำแก้เฉพาะตอนไม่มีคำขอค้างอนุมัติ)

15. ~~แก้ config วันตัดรอบแล้วกระทบปีงบเก่าย้อนหลัง~~ — **แก้แล้ว (2026-08-13)**: รากปัญหาคือ `GetBudgetYear` คำนวณสดจาก config ทุกครั้ง แล้วใช้กับวันที่ไหนก็ได้รวมทั้งอดีต. เพิ่มตาราง **`budget_years` (year, date_start, date_end)** เก็บขอบเขตจริงของแต่ละปีงบ — `GetBudgetYear` เปลี่ยนเป็น **lookup ไม่ใช่คำนวณ**, ช่วงที่สร้างแล้ว = แช่แข็ง, ปีที่ยังไม่ถูกสร้างค่อยใช้ config ใหม่ (lazy materialize ใน `materializeFor`). **Invariant: ทุกช่วงต้องต่อกันสนิท ห้ามมีช่องว่าง/ซ้อนทับ** — ตอนย้ายวันตัดรอบจะเกิด "ปีเปลี่ยนผ่าน" ที่ไม่ครบ 12 เดือน 1 ปี (ถูกต้องตามที่องค์กรจริงทำ; ถ้าไม่บังคับข้อนี้จะเกิดช่วงสุญญากาศที่ไม่มีปีงบครอบ). admin เลือกได้ตอนกดบันทึกผ่าน field `apply-mode`: `next` (default, ไม่แตะปีปัจจุบัน) / `current` (ปิดปีปัจจุบันที่วันตัดรอบใหม่ทันที) → `ApplyBudgetYearChange`. `personnel_repo` (หน้าสถิติ ใช้ร่วมกันทั้ง `/user/statistic` และฝั่ง manager) อ่านขอบเขตจากตารางนี้แทนคำนวณเองแล้ว. ทดสอบทั้ง 2 โหมดจริงแล้ว รวมถึงเคสช่วง "สุญญากาศ" → ต่อกันสนิทถูกต้อง

16. ~~คำขอลาที่คร่อม 2 ปีงบหักโควตาลงปีเดียว~~ — **ปิดช่องแล้ว (2026-08-13)** ด้วยการ**ห้ามยื่นคำขอที่คร่อม/ข้ามปีงบ**แทนการรองรับการหักแยกปี (ตามนโยบายที่ยืนยัน: **ยื่นลาได้เฉพาะภายในปีงบประมาณปัจจุบันเท่านั้น**). `UserRepo.ValidateLeaveWithinCurrentBudgetYear` เรียกใน `CreateLeaveRequest` (`ResendLeaveRequest` ไม่ต้อง — แก้ได้แค่หมายเหตุ/ไฟล์) + endpoint `GET /system/config/budget_year/current` ให้ frontend เอาไปจำกัดปฏิทิน (`DateSelect.budgetStart/budgetEnd`). **หมายเหตุ**: นโยบายนี้บล็อกการลาย้อนหลังข้ามปีงบด้วย (เช่นป่วย 28 ก.ย. แล้วมายื่น 2 ต.ค.) — เป็นที่ยอมรับแล้ว ถ้าภายหลังต้องการรองรับต้องกลับมาทำการหักโควตาแยกปี (`CalculateLeaveDays` คืน `map[int]float64` + อนุมัติ loop หักหลายแถว + `budget_year` คอลัมน์เดียวไม่พอ)

**โค้ดตาย/ซ้ำซ้อน**
9. ~~`internal/repository/stat_repo.go` ไม่ถูกเรียกใช้เลย~~ / ~~`mock_middleware.go` ซ้ำกับ `IsTestMode`~~ — **ลบทั้ง 2 ไฟล์แล้ว (2026-08-12)**: `stat_repo.go` (455 บรรทัด, `NewStatRepo` ไม่มีใครเรียก — ของจริงอยู่ใน `PersonnelRepo.GetPersonnelStatistic`) และ `mock_middleware.go` (`MockAuthMiddleware()` ไม่มีใครเรียก ซ้ำจุดประสงค์กับ `middleware.IsTestMode` ที่ยังใช้งานอยู่จริงใน `JWTMiddleware`). Build + สถิติ endpoint ทดสอบผ่านหลังลบ
11. `UserRepo.GetRoleByEmail` comment ทิ้งไว้ทั้งฟังก์ชัน, `CreateUserFull` ไม่ได้ insert default role ให้ user ใหม่ (ต้องมา assign role แยกทีหลัง)
12. ~~วันแรงงานถูก exclude แค่ใน `CheckHoliday()`~~ — **แก้แล้ว (2026-08-22)**: เดิม hardcode เทียบ `description == "วันแรงงานแห่งชาติ"` อยู่จุดเดียวใน `CheckHoliday()` ทำให้จุดอื่นยังมองเป็นวันหยุด → **ลาคร่อมวันแรงงานไม่ถูกหักโควตา** (ลา 30 เม.ย.–1 พ.ค. หักแค่ 1 วัน) และหน้าสถิติก็ไม่นับเป็นวันทำงาน (ไม่ถูกนับว่าขาด) ทั้งที่ต้องมาทำงานจริง. เพิ่มคอลัมน์ `company_holidays.is_working_day` เป็นแหล่งความจริงเดียว แล้วให้ทุกจุดที่อ่านตารางนี้กรองด้วยกัน (`CalculateLeaveDays`, `personnel_repo` 2 จุด, `CheckHoliday`). `SyncHolidays` ตั้งค่าเริ่มต้นจาก description ตอน insert แต่ `ON CONFLICT` ไม่ทับค่าเดิม → แอดมินแก้เองแล้ว sync รอบถัดไปไม่ล้างทิ้ง. **เหตุผลที่ต้องมี flag นี้**: BOT API เป็น "วันหยุดสถาบันการเงิน" ซึ่งมีวันที่ธนาคารหยุดแต่มหาวิทยาลัยไม่หยุด. ทดสอบแล้ว: ลา 1 พ.ค. หัก 1 วัน / สงกรานต์ยังหัก 0 / `CheckHoliday` ยังตอบถูก

**Comment/error string ส่วนใหญ่เป็นภาษาไทย** — grep หา business term ควรลองทั้งอังกฤษและไทย (เช่น overdue, โควต้า, อนุมัติ)

## Infra
- `docker-compose.yml`: `db` (postgres:alpine, host port 5430→5432, seed จาก `init_db.sql`), `api` (image `downnfalls/attendance_api`, port 3000). `docker-compose.override.yml` local เปลี่ยนเป็น `build: .`
- Env vars: `JWT_SECRET`, `DB_DSN` (ดู `.env.example`); โค้ดอ่าน `SERVER_URL` เพิ่มด้วยแต่ไม่มีใน `.env.example`
