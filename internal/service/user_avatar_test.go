package service

import (
	"context"
	"errors"
	"testing"

	"github.com/raiki02/EG/api/req"
	"github.com/raiki02/EG/config"
	"github.com/raiki02/EG/internal/errs"
)

func TestIsAllowedAvatarURL(t *testing.T) {
	const imgbed = "mini-project.muxixyz.com"

	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "本站 https", raw: "https://mini-project.muxixyz.com/a.png", want: true},
		{name: "本站 http", raw: "http://mini-project.muxixyz.com/a.png", want: true},
		{name: "本站带端口", raw: "https://mini-project.muxixyz.com:8443/a.png", want: true},
		{name: "外链域名", raw: "https://evil.example.com/a.png", want: false},
		{name: "子域名伪装", raw: "https://mini-project.muxixyz.com.evil.com/a.png", want: false},
		{name: "相似域名", raw: "https://mini-project.muxixyz.cn/a.png", want: false},
		{name: "含用户信息", raw: "https://user:pass@mini-project.muxixyz.com/a.png", want: false},
		{name: "非 http scheme", raw: "javascript:alert(1)", want: false},
		{name: "相对路径", raw: "/a.png", want: false},
		{name: "空对象路径", raw: "https://mini-project.muxixyz.com/", want: false},
		{name: "前端错误占位 undefined", raw: "https://mini-project.muxixyz.com/undefined", want: false},
		{name: "前端错误占位 null", raw: "https://mini-project.muxixyz.com/null", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isAllowedAvatarURL(tt.raw, imgbed); got != tt.want {
				t.Fatalf("isAllowedAvatarURL(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}

	if isAllowedAvatarURL("https://mini-project.muxixyz.com/a.png", "") {
		t.Fatal("未配置图床域名时应 fail-closed")
	}
}

func TestUpdateAvatarRejectsExternalURL(t *testing.T) {
	cfg := &config.Conf{}
	cfg.Imgbed.ImgURL = "mini-project.muxixyz.com"
	svc := &UserService{cfg: cfg}

	err := svc.UpdateAvatar(context.Background(), req.UserAvatarReq{AvatarUrl: "https://evil.example.com/pixel.png"}, "2021000001")
	if !errors.Is(err, errs.ErrAvatarURLInvalid) {
		t.Fatalf("外链头像应被拒绝，got %v", err)
	}
}
