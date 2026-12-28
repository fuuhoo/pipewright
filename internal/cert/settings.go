package cert

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// DefaultCheckTime 是每日到期检查的默认时间(服务器本地时间,HH:MM)。
const DefaultCheckTime = "09:00"

// ErrBadCheckTime 表示每日检查时间不是合法的 24 小时制 HH:MM。
var ErrBadCheckTime = errors.New("cert: check time must be HH:MM between 00:00 and 23:59")

// Settings 是证书模块的全局配置(目前只有每日自动检查时间)。
type Settings struct {
	CheckTime string // HH:MM(服务器本地时间)
	UpdatedAt time.Time
}

// SettingsInput 是更新证书全局配置的入参。
type SettingsInput struct {
	CheckTime string
}

// NormalizeCheckTime 把输入归一成 HH:MM;接受 9:00 / 09:00,拒绝越界与非数字。
func NormalizeCheckTime(s string) (string, error) {
	s = strings.TrimSpace(s)
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return "", ErrBadCheckTime
	}
	hh, ok := parseClockPart(parts[0], 1, 2)
	if !ok {
		return "", ErrBadCheckTime
	}
	mm, ok := parseClockPart(parts[1], 2, 2)
	if !ok {
		return "", ErrBadCheckTime
	}
	if hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return "", ErrBadCheckTime
	}
	return fmt.Sprintf("%02d:%02d", hh, mm), nil
}

func parseClockPart(s string, minLen, maxLen int) (int, bool) {
	if len(s) < minLen || len(s) > maxLen {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

func (s *service) GetSettings(ctx context.Context) (*Settings, error) {
	return s.store.getSettings(ctx)
}

func (s *service) SetSettings(ctx context.Context, in SettingsInput) (*Settings, error) {
	ct, err := NormalizeCheckTime(in.CheckTime)
	if err != nil {
		return nil, err
	}
	st := &Settings{CheckTime: ct, UpdatedAt: s.now().UTC()}
	if err := s.store.putSettings(ctx, st); err != nil {
		return nil, err
	}
	return st, nil
}
