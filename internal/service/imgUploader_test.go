package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/qiniu/go-sdk/v7/storage"
	"github.com/raiki02/EG/config"
)

func decodeQiniuPutPolicy(t *testing.T, token string) storage.PutPolicy {
	t.Helper()
	parts := strings.Split(token, ":")
	if len(parts) != 3 {
		t.Fatalf("upload token 格式异常: %q", token)
	}
	raw, err := base64.URLEncoding.DecodeString(parts[2])
	if err != nil {
		raw, err = base64.RawURLEncoding.DecodeString(parts[2])
	}
	if err != nil {
		t.Fatalf("解析 put policy 失败: %v", err)
	}
	var policy storage.PutPolicy
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatalf("反序列化 put policy 失败: %v", err)
	}
	return policy
}

func TestGenQINIUTokenScopedToUserPrefix(t *testing.T) {
	cfg := &config.Conf{}
	cfg.JWT.Key = "test-jwt-key-with-enough-length-0123456789"
	cfg.Imgbed.AccessKey = "test-ak"
	cfg.Imgbed.SecretKey = "test-sk"
	cfg.Imgbed.Bucket = "test-bucket"
	iu := NewImgUploader(cfg)

	policy := decodeQiniuPutPolicy(t, iu.GenQINIUToken(context.Background(), "2021000001"))
	const wantPrefix = "uid/"
	if !strings.HasPrefix(policy.Scope, "test-bucket:"+wantPrefix) || !strings.HasSuffix(policy.Scope, "/") {
		t.Fatalf("scope = %q, want 用户随机前缀", policy.Scope)
	}
	if strings.Contains(policy.Scope, "2021000001") || strings.Contains(policy.SaveKey, "2021000001") {
		t.Fatalf("scope/saveKey 不应包含明文学号: scope=%q saveKey=%q", policy.Scope, policy.SaveKey)
	}
	prefix := strings.TrimPrefix(policy.Scope, "test-bucket:")
	if !strings.HasPrefix(policy.SaveKey, prefix) {
		t.Fatalf("saveKey = %q 应在 scope 前缀 %q 内", policy.SaveKey, prefix)
	}
	if policy.IsPrefixalScope != 1 {
		t.Fatalf("isPrefixalScope = %d, want 1", policy.IsPrefixalScope)
	}
	if policy.InsertOnly != 1 {
		t.Fatalf("insertOnly = %d, want 1", policy.InsertOnly)
	}
	if !policy.ForceSaveKey {
		t.Fatal("forceSaveKey 应为 true，确保不传 key 的旧表单也能落到受控对象名")
	}
	if policy.MimeLimit != "" || policy.FsizeLimit != 0 {
		t.Fatalf("现有客户端未处理上传大小/MIME 失败，不应额外收紧: mimeLimit=%q fsizeLimit=%d", policy.MimeLimit, policy.FsizeLimit)
	}

	// 同一用户前缀稳定，不同用户隔离，每次签发的对象名不重复。
	again := decodeQiniuPutPolicy(t, iu.GenQINIUToken(context.Background(), "2021000001"))
	if again.Scope != policy.Scope {
		t.Fatalf("同一用户 scope 应稳定: %q vs %q", again.Scope, policy.Scope)
	}
	if again.SaveKey == policy.SaveKey {
		t.Fatalf("每次上传应生成不同 saveKey，避免 insertOnly 覆盖失败: %q", again.SaveKey)
	}
	other := decodeQiniuPutPolicy(t, iu.GenQINIUToken(context.Background(), "2021000002"))
	if other.Scope == policy.Scope {
		t.Fatalf("不同用户 scope 不应相同: %q", other.Scope)
	}
}

func TestGenQINIUTokenStableAcrossInstances(t *testing.T) {
	cfg := &config.Conf{}
	cfg.JWT.Key = "test-jwt-key-with-enough-length-0123456789"
	cfg.Imgbed.AccessKey = "test-ak"
	cfg.Imgbed.SecretKey = "test-sk"
	cfg.Imgbed.Bucket = "test-bucket"
	const sid = "2021000001"
	p := decodeQiniuPutPolicy(t, NewImgUploader(cfg).GenQINIUToken(context.Background(), sid))
	q := decodeQiniuPutPolicy(t, NewImgUploader(cfg).GenQINIUToken(context.Background(), sid))
	if p.Scope != q.Scope || p.SaveKey == q.SaveKey {
		t.Fatal("same stable config should produce same prefix and distinct object keys")
	}
}
