FROM golang:1.25-alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -o myapp ./cmd/api/main.go

FROM alpine:latest

# tzdata: alpine ไม่มี timezone database ติดมาด้วย ทำให้ time.LoadLocation("Asia/Bangkok") fail เสมอ
RUN apk add --no-cache tzdata

WORKDIR /app

RUN mkdir -p ./uploads

COPY --from=builder /app/myapp .

EXPOSE 3000

CMD ["./myapp"]