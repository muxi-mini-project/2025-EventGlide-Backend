package service

import (
	"context"
	"errors"
	"strings"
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
		{name: "HTTP 降级", raw: "http://mini-project.muxixyz.com/a.png", want: false},
		{name: "非配置端口", raw: "https://mini-project.muxixyz.com:8443/a.png", want: false},
		{name: "显式默认 HTTPS 端口", raw: "https://mini-project.muxixyz.com:443/a.png", want: true},
		{name: "外链域名", raw: "https://evil.example.com/a.png", want: false},
		{name: "子域名伪装", raw: "https://mini-project.muxixyz.com.evil.com/a.png", want: false},
		{name: "相似域名", raw: "https://mini-project.muxixyz.cn/a.png", want: false},
		{name: "含用户信息", raw: "https://user:pass@mini-project.muxixyz.com/a.png", want: false},
		{name: "非 http scheme", raw: "javascript:alert(1)", want: false},
		{name: "相对路径", raw: "/a.png", want: false},
		{name: "空对象路径", raw: "https://mini-project.muxixyz.com/", want: false},
		{name: "前端错误占位 undefined", raw: "https://mini-project.muxixyz.com/undefined", want: false},
		{name: "前端错误占位 null", raw: "https://mini-project.muxixyz.com/null", want: false},
		{name: "点段根路径", raw: "https://mini-project.muxixyz.com/a/..", want: false},
		{name: "编码点段", raw: "https://mini-project.muxixyz.com/a/%2e%2e", want: false},
		{name: "编码占位", raw: "https://mini-project.muxixyz.com/%75ndefined", want: false},
		{name: "新七牛路径格式", raw: "https://mini-project.muxixyz.com/uid/1a2b3c4d5e/ae4492f5-68e9-41e9-b3ed-b4f0924abe2f", want: true},
		{name: "超出数据库头像列长度", raw: "https://mini-project.muxixyz.com/" + strings.Repeat("x", 256), want: false},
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

func TestIsAllowedAvatarURLExplicitOrigin(t *testing.T) {
	if !isAllowedAvatarURL("https://mini-project.muxixyz.com:8443/a.png", "https://mini-project.muxixyz.com:8443") {
		t.Fatal("explicit configured HTTPS port should work")
	}
	if isAllowedAvatarURL("https://mini-project.muxixyz.com/a.png", "https://mini-project.muxixyz.com:8443") {
		t.Fatal("different port must be rejected")
	}
	if !isAllowedAvatarURL("http://localhost:8080/a.png", "http://localhost:8080") {
		t.Fatal("explicit local development HTTP origin should work")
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
