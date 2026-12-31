package config

import (
	"bytes"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/raiki02/EG/pkg/encrypt"
	"testing"

	"github.com/spf13/viper"
)

// TestNacosConfParses 拉一次线上 Nacos 配置并走真实的 decodeConf：
// 覆盖"发布出去的审核配置能不能被这份代码解析"这条路径——子项/标量两种写法、非法取值
// 都发生在这一层，而普通单测里的配置是手写的，挡不住配置形态与代码脱节。
//
// 只解码 auditor.effect 这一棵子树：一是避开 DSN 等含凭据的字段，错误信息里不会出现它们；
// 二是范围明确，失败信息只涉及审核配置。
//
// 跳过与失败的边界：只有"配置确实拉到了、但当前代码解析不了/取值非法"才算失败。
// 环境变量未配置、或 runner 到 Nacos 不可达（内网服务，GitHub runner 通常连不上）时跳过，
// 并打一条明确的日志——网络问题不该把构建打红，但也不能让人误以为门禁跑过了。
// 需要真正校验线上配置时，在能访问 Nacos 的机器上跑：
//
//	EVENTGLIDE_NACOS_CONF='...' go test ./config/ -run TestNacosConfParses -v
func TestNacosConfParses(t *testing.T) {
	if os.Getenv(EgConf) == "" {
		t.Skipf("%s 未配置，跳过线上配置校验", EgConf)
	}

	content, err := getConfigFromNacos(EgConf)
	if err != nil {
		t.Skipf("拉取线上 Nacos 配置失败，本次未校验线上配置（需要校验请到能访问 Nacos 的机器上跑）: %v", err)
	}

	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewBufferString(content)); err != nil {
		t.Fatalf("线上配置不是合法 YAML（只报行列，不回显内容）: %v", err)
	}

	var probe struct {
		Auditor struct {
			Effect AuditorEffect `mapstructure:"effect"`
		} `mapstructure:"auditor"`
	}
	if err := decodeConf(v, &probe); err != nil {
		t.Fatalf("线上 auditor.effect 无法被当前代码解析（发布前必须确认）: %v", err)
	}

	// 拼错会被归一化静默回退默认值，这里把"配置里写错"单独抓出来。
	for _, item := range []struct{ key, value string }{
		{"auditor.effect.activity", probe.Auditor.Effect.Activity},
		{"auditor.effect.post", probe.Auditor.Effect.Post},
	} {
		if item.value != "" && item.value != EffectFast && item.value != EffectSlow {
			t.Errorf("%s = %q 非法，只接受 %s/%s", item.key, item.value, EffectFast, EffectSlow)
		}
	}
	// 只打印归一化后的模式，配置内容（含凭据）不进日志。
	t.Logf("线上审核模式：activity=%s post=%s",
		(AuditorConf{Effect: probe.Auditor.Effect}).ActivityMode(),
		(AuditorConf{Effect: probe.Auditor.Effect}).PostMode())
}

// Opt-in deployment preflight: never print remote configuration or raw
// decoder/SDK error text. Not part of normal CI.
func TestProductionSecretPreflight(t *testing.T) {
	if os.Getenv("EVENTGLIDE_VERIFY_SECRETS") != "1" {
		t.Skip("explicit preflight opt-in required")
	}
	if os.Getenv(EgConf) == "" {
		t.Fatal("Nacos DSN required")
	}
	content, err := getConfigFromNacos(EgConf)
	if err != nil {
		t.Fatal("Nacos preflight read failed")
	}
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewBufferString(content)); err != nil {
		t.Fatal("config parse failed")
	}
	var conf Conf
	if err := decodeConf(v, &conf); err != nil {
		t.Fatal("config decode failed")
	}
	pii := conf.PIIKey
	if pii == "" {
		pii = os.Getenv(encrypt.EnvKey)
	}
	jwtPresent := strings.TrimSpace(conf.JWT.Key) != ""
	jwtValid := validateSecret("jwt", conf.JWT.Key, minSecretLen) == nil
	piiPresent := strings.TrimSpace(pii) != ""
	piiValid := validateSecret("pii", pii, 1) == nil
	piiStrong := validateSecret("pii", pii, minSecretLen) == nil
	regionPresent := strings.TrimSpace(conf.Auditor.Region) != ""
	apiKey := strings.TrimSpace(conf.Auditor.ApiKey)
	_, placeholder := secretPlaceholders[apiKey]
	auditorKeyValid := apiKey != "" && !placeholder
	_, _, _, _, _, _, _, scheme, dsnErr := parseNacosDSN(EgConf)
	tlsRequested := dsnErr == nil && scheme == "https"
	base := strings.TrimSpace(conf.Imgbed.ImgURL)
	imgURLPresent := base != ""
	bare := !strings.Contains(base, "://")
	origin := base
	if bare {
		origin = "https://" + base
	}
	u, imgErr := url.Parse(origin)
	imgURLValid := imgErr == nil && u != nil && u.User == nil && u.Hostname() != "" && (u.Scheme == "http" || u.Scheme == "https")
	imgHTTPS := imgURLValid && u.Scheme == "https"
	portValid := imgURLValid
	if portValid && u.Port() != "" {
		n, err := strconv.ParseUint(u.Port(), 10, 16)
		portValid = err == nil && n > 0
	}
	imgFECompatible := imgURLValid && portValid && imgHTTPS && bare && base == conf.Imgbed.ImgURL && !strings.HasSuffix(base, ":") && u.Path == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""

	t.Logf("nacos_read_ok=true config_decode_ok=true https_requested=%t jwt_present=%t jwt_valid=%t pii_present=%t pii_valid=%t pii_strong=%t auditor_region_present=%t auditor_key_valid=%t imgbed_url_present=%t imgbed_url_valid=%t imgbed_https=%t imgbed_fe_compatible=%t", tlsRequested, jwtPresent, jwtValid, piiPresent, piiValid, piiStrong, regionPresent, auditorKeyValid, imgURLPresent, imgURLValid, imgHTTPS, imgFECompatible)
	if !jwtValid || !piiValid || !regionPresent || !auditorKeyValid {
		t.Fatal("critical config preflight failed")
	}

}
