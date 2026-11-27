package common

import (
	"fmt"
	"time"
)

// BeijingTZ is fixed UTC+8 so all stored/formatted timestamps match Paddock's China-standard contract
// regardless of container TZ env.
var BeijingTZ = time.FixedZone("Asia/Shanghai", 8*3600)

// NowBeijing returns the current time in UTC+8.
func NowBeijing() time.Time {
	return time.Now().In(BeijingTZ)
}

// FormatBeijing formats a timestamp as "YYYY-MM-DD HH:MM" in Beijing time.
func FormatBeijing(t time.Time) string {
	return t.In(BeijingTZ).Format("2006-01-02 15:04")
}

// FormatBeijingFull formats a timestamp as "YYYY-MM-DD HH:MM:SS" in Beijing time.
func FormatBeijingFull(t time.Time) string {
	return t.In(BeijingTZ).Format("2006-01-02 15:04:05")
}

// FormatLapMs formats lap duration milliseconds into "M:SS.mmm" (including 0:SS.mmm when under 60s).
func FormatLapMs(ms int32) string {
	if ms < 0 {
		ms = 0
	}
	mins := ms / 60000
	secs := (ms % 60000) / 1000
	rem := ms % 1000
	return fmt.Sprintf("%d:%02d.%03d", mins, secs, rem)
}

// CooldownRemaining computes remaining cooldown seconds from a nullable updated_at timestamp.
func CooldownRemaining(updatedAt *time.Time, cooldown time.Duration, now time.Time) int64 {
	if updatedAt == nil {
		return 0
	}
	until := updatedAt.Add(cooldown)
	if !until.After(now) {
		return 0
	}
	return int64(until.Sub(now).Seconds()) + 1
}

// FormatCooldownMessage formats a remaining duration into a clear Chinese message.
func FormatCooldownMessage(actionLabel string, secs int64) string {
	days := (secs + 86399) / 86400
	if days < 1 {
		days = 1
	}
	return fmt.Sprintf("%s冷却中，还需等待约 %d 天", actionLabel, days)
}
