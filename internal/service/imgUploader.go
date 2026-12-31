package service

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/google/uuid"
	"github.com/qiniu/go-sdk/v7/auth"
	"github.com/qiniu/go-sdk/v7/storage"
	"github.com/raiki02/EG/config"
)

var _ ImgUploaderHdl = &ImgUploader{}

type ImgUploaderHdl interface {
	GenQINIUToken(context.Context, string) string
}

type ImgUploader struct {
	AccessKey   string
	SerectKey   string
	Bucket      string
	ImgUrl      string
	scopeSecret []byte
}

func NewImgUploader(cfg *config.Conf) *ImgUploader {
	img := &ImgUploader{
		AccessKey: cfg.Imgbed.AccessKey,
		SerectKey: cfg.Imgbed.SecretKey,
		Bucket:    cfg.Imgbed.Bucket,
		ImgUrl:    cfg.Imgbed.ImgURL,
	}
	// 用 JWT 密钥派生独立的上传路径密钥，避免对象名暴露学号；
	// 若当前配置没有密钥（尚未合并配置校验分支），用进程级随机密钥兜底。
	if strings.TrimSpace(cfg.JWT.Key) == "" {
		seed := make([]byte, 32)
		if _, err := rand.Read(seed); err != nil {
			panic(err)
		}
		img.scopeSecret = seed
	} else {
		sum := sha256.Sum256([]byte("eventglide-upload-scope:" + cfg.JWT.Key))
		img.scopeSecret = sum[:]
	}
	return img
}

// uploadPrefix 返回用户的固定随机目录标识：同一用户稳定、不同用户隔离，且不含明文学号。
func (iu *ImgUploader) uploadPrefix(studentId string) string {
	mac := hmac.New(sha256.New, iu.scopeSecret)
	_, _ = mac.Write([]byte(studentId))
	return hex.EncodeToString(mac.Sum(nil))[:24]
}

// GenQINIUToken 为当前用户签发仅能写入自己前缀的图片上传凭证，
// 并通过 saveKey 兼容不传 key 的旧上传表单；对象名不包含学号，避免直链泄露。
// SaveKey 与 token 绑定，一个 token 只对应一个对象名，调用方每次上传都需要重新获取 token。
func (iu *ImgUploader) GenQINIUToken(c context.Context, studentId string) string {
	prefix := "uid/" + iu.uploadPrefix(studentId) + "/"
	mac := auth.New(iu.AccessKey, iu.SerectKey)
	putPolicy := storage.PutPolicy{
		Scope:           iu.Bucket + ":" + prefix,
		IsPrefixalScope: 1,
		InsertOnly:      1,
		SaveKey:         prefix + uuid.NewString(),
		ForceSaveKey:    true,
		Expires:         3600,
		MimeLimit:       "image/*",
		FsizeLimit:      10 << 20,
	}
	upToken := putPolicy.UploadToken(mac)
	return upToken
}
