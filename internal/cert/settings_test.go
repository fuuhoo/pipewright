package cert

import (
	"context"
	"errors"
	"testing"

	"github.com/fuuhoo/pipewright/internal/storetest"
)

func TestNormalizeCheckTime(t *testing.T) {
	ok := []struct{ in, want string }{
		{"09:00", "09:00"},
		{" 9:05 ", "09:05"},
		{"23:59", "23:59"},
		{"00:00", "00:00"},
		{"7:30", "07:30"},
	}
	for _, c := range ok {
		got, err := NormalizeCheckTime(c.in)
		if err != nil || got != c.want {
			t.Errorf("NormalizeCheckTime(%q) = %q, %v;期望 %q", c.in, got, err, c.want)
		}
	}
	bad := []string{"", "9", "24:00", "23:60", "9:60", "-1:00", "09:0", "09:000", "aa:bb", "09:00:00"}
	for _, in := range bad {
		if got, err := NormalizeCheckTime(in); !errors.Is(err, ErrBadCheckTime) {
			t.Errorf("NormalizeCheckTime(%q) = %q, %v;期望 ErrBadCheckTime", in, got, err)
		}
	}
}

func TestCertSettingsDefaultAndUpdate(t *testing.T) {
	st := storetest.Open(t)
	svc := newSvc(t, st.DB, fakeSeal{})
	ctx := context.Background()

	got, err := svc.GetSettings(ctx)
	if err != nil {
		t.Fatalf("读默认设置: %v", err)
	}
	if got.CheckTime != DefaultCheckTime {
		t.Errorf("默认检查时间 = %q,期望 %q", got.CheckTime, DefaultCheckTime)
	}

	saved, err := svc.SetSettings(ctx, SettingsInput{CheckTime: " 7:30 "})
	if err != nil {
		t.Fatalf("更新检查时间: %v", err)
	}
	if saved.CheckTime != "07:30" || !saved.UpdatedAt.Equal(testNow) {
		t.Errorf("保存结果 = %+v,期望 07:30 @ testNow", saved)
	}
	got, err = svc.GetSettings(ctx)
	if err != nil {
		t.Fatalf("回读设置: %v", err)
	}
	if got.CheckTime != "07:30" || !got.UpdatedAt.Equal(testNow) {
		t.Errorf("回读 = %+v,期望 07:30 @ testNow", got)
	}

	if _, err := svc.SetSettings(ctx, SettingsInput{CheckTime: "25:00"}); !errors.Is(err, ErrBadCheckTime) {
		t.Errorf("非法时间 = %v,期望 ErrBadCheckTime", err)
	}
	if got, _ := svc.GetSettings(ctx); got.CheckTime != "07:30" {
		t.Errorf("非法更新不该改掉原值: %q", got.CheckTime)
	}
}
