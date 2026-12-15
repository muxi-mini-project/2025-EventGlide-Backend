package config

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nacos-group/nacos-sdk-go/clients"
	"github.com/nacos-group/nacos-sdk-go/clients/cache"
	"github.com/nacos-group/nacos-sdk-go/common/constant"
	nacoslogger "github.com/nacos-group/nacos-sdk-go/common/logger"
	"github.com/nacos-group/nacos-sdk-go/util"
	"github.com/spf13/viper"
)

func TestParseNacosDSN(t *testing.T) {
	t.Setenv(EgConf, "127.0.0.1:8848?namespace=ns1&username=user1&password=pass1&group=grp1&dataId=cfg1")

	server, port, ns, user, pass, group, dataId, scheme, err := parseNacosDSN(EgConf)
	if err != nil {
		t.Fatalf("parseNacosDSN error: %v", err)
	}
	if server != "127.0.0.1" {
		t.Fatalf("server = %q", server)
	}
	if port != 8848 {
		t.Fatalf("port = %d", port)
	}
	if ns != "ns1" {
		t.Fatalf("ns = %q", ns)
	}
	if user != "user1" || pass != "pass1" {
		t.Fatalf("user/pass = %q/%q", user, pass)
	}
	if group != "grp1" || dataId != "cfg1" {
		t.Fatalf("group/dataId = %q/%q", group, dataId)
	}
	if scheme != "http" {
		t.Fatalf("default scheme = %q, want http", scheme)
	}
}

func TestParseNacosDSNDefaults(t *testing.T) {
	t.Setenv(EgConf, "nacos.example.com")

	server, port, ns, _, _, group, dataId, scheme, err := parseNacosDSN(EgConf)
	if err != nil {
		t.Fatalf("parseNacosDSN error: %v", err)
	}
	if server != "nacos.example.com" {
		t.Fatalf("server = %q", server)
	}
	if port != 8848 {
		t.Fatalf("default port = %d", port)
	}
	if ns != "public" {
		t.Fatalf("default ns = %q", ns)
	}
	if group != "" || dataId != "" {
		t.Fatalf("empty group/dataId = %q/%q", group, dataId)
	}
	if scheme != "http" {
		t.Fatalf("default scheme = %q, want http", scheme)
	}
}

func TestParseNacosDSNMissingEnv(t *testing.T) {
	t.Setenv(EgConf, "")
	if _, _, _, _, _, _, _, _, err := parseNacosDSN(EgConf); err == nil {
		t.Fatal("expected error when env missing")
	}
}

func TestUnmarshalConf(t *testing.T) {
	content := `
mysql:
  dsn: "user:pass@tcp(127.0.0.1:3306)/eg?charset=utf8mb4"
  maxIdleConns: 20
  maxOpenConns: 100
  connMaxLifetime: 1h
  connMaxIdleTime: 10m
redis:
  addr: "127.0.0.1:6379"
  password: "rpass"
jwt:
  key: "jwt-secret"
  ttl: 259200
imgbed:
  accessKey: "ak"
  secretKey: "sk"
  bucket: "bucket"
auditor:
  hookUrl: "http://localhost:8081"
  apiKey: "apikey"
  effect: "slow"
kafka:
  addr: "127.0.0.1:9092"
log:
  path: "./log"
  maxSize: 100
shenlongConf:
  api: "http://shenlong"
  interval: 67
  retry: 3
piiKey: "test-pii-key"
`
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewBufferString(content)); err != nil {
		t.Fatalf("ReadConfig error: %v", err)
	}

	var c Conf
	if err := decodeConf(v, &c); err != nil {
		t.Fatalf("decodeConf error: %v", err)
	}

	if c.Mysql.DSN != "user:pass@tcp(127.0.0.1:3306)/eg?charset=utf8mb4" {
		t.Fatalf("mysql.dsn = %q", c.Mysql.DSN)
	}
	if c.Mysql.MaxIdleConns != 20 || c.Mysql.MaxOpenConns != 100 {
		t.Fatalf("mysql conns = %d/%d", c.Mysql.MaxIdleConns, c.Mysql.MaxOpenConns)
	}
	if c.Mysql.ConnMaxLifetime != time.Hour || c.Mysql.ConnMaxIdleTime != 10*time.Minute {
		t.Fatalf("mysql lifetimes = %v/%v", c.Mysql.ConnMaxLifetime, c.Mysql.ConnMaxIdleTime)
	}
	if c.Redis.Addr != "127.0.0.1:6379" {
		t.Fatalf("redis.addr = %q", c.Redis.Addr)
	}
	if c.JWT.Key != "jwt-secret" || c.JWT.Ttl != 259200 {
		t.Fatalf("jwt = %q/%d", c.JWT.Key, c.JWT.Ttl)
	}
	// 标量 effect 只作用于活动，帖子继续按自己的子项解析（未配置 → 默认 fast）。
	if c.Auditor.Effect.Activity != "slow" || c.Auditor.Effect.Post != "" {
		t.Fatalf("auditor.effect = %+v", c.Auditor.Effect)
	}
	if got := c.Auditor.PostMode(); got != EffectFast {
		t.Fatalf("PostMode() = %q, want %q（标量不改变帖子策略）", got, EffectFast)
	}
	if c.ShenlongConf.Interval != 67 || c.ShenlongConf.Retry != 3 {
		t.Fatalf("shenlong = %d/%d", c.ShenlongConf.Interval, c.ShenlongConf.Retry)
	}
	if c.PIIKey != "test-pii-key" {
		t.Fatalf("piiKey = %q", c.PIIKey)
	}
}

// TestActivityMode 活动只认显式 fast，其余一律 fail-closed 按 slow。
func TestActivityMode(t *testing.T) {
	cases := []struct {
		name   string
		effect string
		want   string
	}{
		{name: "fast", effect: EffectFast, want: EffectFast},
		{name: "slow", effect: EffectSlow, want: EffectSlow},
		{name: "未配置", effect: "", want: EffectSlow},
		{name: "大小写不匹配", effect: "FAST", want: EffectSlow},
		{name: "非法值", effect: "unknown", want: EffectSlow},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := (AuditorConf{Effect: AuditorEffect{Activity: tc.effect}}).ActivityMode()
			if got != tc.want {
				t.Fatalf("ActivityMode(activity=%q) = %q, want %q", tc.effect, got, tc.want)
			}
		})
	}
}

// TestPostMode 帖子默认先发后审（fast），只有显式 slow 才改成先审后发；
// 非法值同样回退到默认 fast，不会把配错的值当成 slow 或反过来。
func TestPostMode(t *testing.T) {
	cases := []struct {
		name   string
		effect string
		want   string
	}{
		{name: "fast", effect: EffectFast, want: EffectFast},
		{name: "slow", effect: EffectSlow, want: EffectSlow},
		{name: "未配置", effect: "", want: EffectFast},
		{name: "大小写不匹配", effect: "Slow", want: EffectFast},
		{name: "非法值", effect: "unknown", want: EffectFast},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := (AuditorConf{Effect: AuditorEffect{Post: tc.effect}}).PostMode()
			if got != tc.want {
				t.Fatalf("PostMode(post=%q) = %q, want %q", tc.effect, got, tc.want)
			}
		})
	}
}

// TestDecodeConfEffect 覆盖 auditor.effect 的两种写法：
// 标量表示活动与帖子共用同一个值，映射表示分开配置，缺省子项各按默认。
func TestDecodeConfEffect(t *testing.T) {
	cases := []struct {
		name         string
		content      string
		wantActivity string
		wantPost     string
	}{
		{name: "标量 fast 只作用于活动", content: "auditor:\n  effect: fast\n", wantActivity: EffectFast, wantPost: EffectFast},
		{name: "标量 slow 不影响帖子", content: "auditor:\n  effect: slow\n", wantActivity: EffectSlow, wantPost: EffectFast},
		{name: "映射分开配置", content: "auditor:\n  effect:\n    activity: slow\n    post: fast\n", wantActivity: EffectSlow, wantPost: EffectFast},
		{name: "映射只配帖子", content: "auditor:\n  effect:\n    post: slow\n", wantActivity: EffectSlow, wantPost: EffectSlow},
		{name: "映射只配活动", content: "auditor:\n  effect:\n    activity: fast\n", wantActivity: EffectFast, wantPost: EffectFast},
		{name: "非字符串标量按非法值回退默认", content: "auditor:\n  effect: 1\n", wantActivity: EffectSlow, wantPost: EffectFast},
		{name: "未配置", content: "auditor:\n  hookUrl: \"http://localhost\"\n", wantActivity: EffectSlow, wantPost: EffectFast},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := viper.New()
			v.SetConfigType("yaml")
			if err := v.ReadConfig(bytes.NewBufferString(tc.content)); err != nil {
				t.Fatalf("ReadConfig error: %v", err)
			}
			var c Conf
			if err := decodeConf(v, &c); err != nil {
				t.Fatalf("decodeConf error: %v", err)
			}
			if got := c.Auditor.ActivityMode(); got != tc.wantActivity {
				t.Fatalf("ActivityMode() = %q, want %q", got, tc.wantActivity)
			}
			if got := c.Auditor.PostMode(); got != tc.wantPost {
				t.Fatalf("PostMode() = %q, want %q", got, tc.wantPost)
			}
		})
	}
}

func TestUnmarshalConfRejectsNonYAML(t *testing.T) {
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewBufferString("mysql: [not-a-map")); err == nil {
		t.Fatal("expected error for invalid yaml")
	} else if !strings.Contains(err.Error(), "yaml") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestConfExampleParses conf-example.yaml 必须能被真实解析，且活动/帖子的审核模式符合预期。
// 这个用例挡住"示例文件与代码默认值/字段结构脱节"这类事故（配置错一次，线上就按错的策略跑）。
func TestConfExampleParses(t *testing.T) {
	raw, err := os.ReadFile("conf-example.yaml")
	if err != nil {
		t.Fatalf("read conf-example.yaml: %v", err)
	}

	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewBuffer(raw)); err != nil {
		t.Fatalf("ReadConfig error: %v", err)
	}

	var c Conf
	if err := decodeConf(v, &c); err != nil {
		t.Fatalf("decodeConf error: %v", err)
	}
	if got := c.Auditor.ActivityMode(); got != EffectSlow {
		t.Fatalf("conf-example 活动模式 = %q, want %q", got, EffectSlow)
	}
	if got := c.Auditor.PostMode(); got != EffectFast {
		t.Fatalf("conf-example 帖子模式 = %q, want %q", got, EffectFast)
	}
}

// TestDecodeConfKeepsWeakSliceHook viper 默认会把 "1,2" 弱转成任意切片类型；
// 自定义 effect 钩子后必须保留这个行为，否则 []int 字段会解析失败。
func TestDecodeConfKeepsWeakSliceHook(t *testing.T) {
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewBufferString("ports: 1,2\n")); err != nil {
		t.Fatalf("ReadConfig error: %v", err)
	}

	var out struct {
		Ports []int `mapstructure:"ports"`
	}
	if err := decodeConf(v, &out); err != nil {
		t.Fatalf("decodeConf error: %v", err)
	}
	if len(out.Ports) != 2 || out.Ports[0] != 1 || out.Ports[1] != 2 {
		t.Fatalf("ports = %v, want [1 2]", out.Ports)
	}
}

func TestValidateConfSecretsRejectsWeakOrPlaceholder(t *testing.T) {
	t.Setenv("EG_PII_KEY", "")
	validKey := strings.Repeat("a", 32)
	base := func() *Conf {
		c := &Conf{}
		c.JWT.Key = validKey
		c.PIIKey = validKey
		c.Auditor.Region = "http://localhost:8080/api/v1"
		c.Auditor.ApiKey = "real-api-key"
		return c
	}

	tests := []struct {
		name    string
		mutate  func(*Conf)
		wantErr bool
	}{
		{name: "合法密钥", mutate: func(c *Conf) {}, wantErr: false},
		{name: "JWT 占位符", mutate: func(c *Conf) { c.JWT.Key = "secret-key-for-jwt" }, wantErr: true},
		{name: "JWT 历史弱密钥", mutate: func(c *Conf) { c.JWT.Key = "muxi-secret-key" }, wantErr: true},
		{name: "JWT 长度不足", mutate: func(c *Conf) { c.JWT.Key = "short-key" }, wantErr: true},
		{name: "PII 占位符", mutate: func(c *Conf) { c.PIIKey = "your-pii-encryption-key" }, wantErr: true},
		{name: "PII 长度不足", mutate: func(c *Conf) { c.PIIKey = "short" }, wantErr: true},
		{name: "JWT 全空白", mutate: func(c *Conf) { c.JWT.Key = strings.Repeat(" ", 32) }, wantErr: true},
		{name: "auditor apiKey 占位符", mutate: func(c *Conf) { c.Auditor.ApiKey = "apiKey" }, wantErr: true},
		{name: "auditor apiKey 空值拒绝", mutate: func(c *Conf) { c.Auditor.ApiKey = "" }, wantErr: true},
		{name: "auditor region 空值拒绝", mutate: func(c *Conf) { c.Auditor.Region = "" }, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := base()
			tt.mutate(c)
			err := validateConfSecrets(c)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateConfSecrets() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestReadLocalConfigNoExampleFallback conf.yaml 缺失时不能静默回退到公开示例配置。
func TestReadLocalConfigNoExampleFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(dir+"/config", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/config/conf-example.yaml", []byte("jwt:\n  key: secret-key-for-jwt\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv(LocalConfPathEnv, "")

	if _, err := readLocalConfig(); err == nil {
		t.Fatal("只有 conf-example.yaml 时不应回退成功")
	}

	if err := os.WriteFile(dir+"/config/conf.yaml", []byte("jwt:\n  key: ok\n"), 0644); err != nil {
		t.Fatal(err)
	}
	content, err := readLocalConfig()
	if err != nil {
		t.Fatalf("存在 conf.yaml 时应读取成功: %v", err)
	}
	if !strings.Contains(content, "key: ok") {
		t.Fatalf("读取内容不符: %q", content)
	}
}

func TestValidateConfSecretsAllowsPIIEnvFallback(t *testing.T) {
	validKey := strings.Repeat("a", 32)
	c := &Conf{}
	c.JWT.Key = validKey
	c.Auditor.Region = "http://localhost:8080/api/v1"
	c.Auditor.ApiKey = "real-api-key"

	t.Setenv("EG_PII_KEY", validKey)
	if err := validateConfSecrets(c); err != nil {
		t.Fatalf("piiKey 为空时应回退 EG_PII_KEY，got %v", err)
	}

	t.Setenv("EG_PII_KEY", "")
	if err := validateConfSecrets(c); err == nil {
		t.Fatal("piiKey 与环境变量都缺失时应校验失败")
	}
}

func TestParseNacosDSNScheme(t *testing.T) {
	t.Setenv(EgConf, "nacos.example.com:8848?dataId=cfg&scheme=HTTPS")
	if _, _, _, _, _, _, _, scheme, err := parseNacosDSN(EgConf); err != nil {
		t.Fatalf("parseNacosDSN error: %v", err)
	} else if scheme != "https" {
		t.Fatalf("scheme = %q, want https", scheme)
	}

	t.Setenv(EgConf, "nacos.example.com?dataId=cfg&scheme=ftp")
	if _, _, _, _, _, _, _, _, err := parseNacosDSN(EgConf); err == nil {
		t.Fatal("非法 scheme 应报错")
	}
}

func TestRestrictCachePerms(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "config")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sub, "app")
	if err := os.WriteFile(file, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := restrictCachePerms(root); err != nil {
		t.Fatalf("restrictCachePerms error: %v", err)
	}
	fi, err := os.Stat(sub)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir perm = %o, want 0700", fi.Mode().Perm())
	}
	fi, err = os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file perm = %o, want 0600", fi.Mode().Perm())
	}
}

func TestParseNacosDSNRejectsMalformedOrAmbiguousScheme(t *testing.T) {
	cases := map[string]string{
		"malformed query": "nacos.example.com:8848?password=SUPER_SECRET_VALUE&scheme=%ZZ",
		"empty scheme":    "nacos.example.com:8848?dataId=cfg&scheme=",
		"duplicate":       "nacos.example.com:8848?dataId=cfg&scheme=http&scheme=https",
		"invalid":         "nacos.example.com:8848?dataId=cfg&scheme=ftp",
	}
	for name, dsn := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv(EgConf, dsn)
			_, _, _, _, _, _, _, _, err := parseNacosDSN(EgConf)
			if err == nil {
				t.Fatalf("expected error for %q", dsn)
			}
			if strings.Contains(err.Error(), "SUPER_SECRET_VALUE") {
				t.Fatalf("error 不应包含原始 DSN/密码: %v", err)
			}
		})
	}
}

func TestRestrictCachePermsRejectsSymlinks(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatal(err)
	}

	rootLink := filepath.Join(base, "root-link")
	if err := os.Symlink(target, rootLink); err != nil {
		t.Fatal(err)
	}
	if err := restrictCachePerms(rootLink); err == nil {
		t.Fatal("根路径为符号链接时应拒绝")
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Fatalf("拒绝根链接时不应修改目标权限: mode=%o", fi.Mode().Perm())
	}

	root := filepath.Join(base, "root")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	childLink := filepath.Join(root, "config")
	if err := os.Symlink(target, childLink); err != nil {
		t.Fatal(err)
	}
	if err := restrictCachePerms(root); err == nil {
		t.Fatal("子路径为符号链接时应拒绝")
	}
	fi, err = os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Fatalf("拒绝子链接时不应修改目标权限: mode=%o", fi.Mode().Perm())
	}
}

func TestPrepareNacosCacheDir(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	if err := prepareNacosCacheDir(root); err != nil {
		t.Fatalf("prepareNacosCacheDir error: %v", err)
	}
	for _, dir := range []string{root, filepath.Join(root, "config")} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %o, want 0700", dir, fi.Mode().Perm())
		}
	}

	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatal(err)
	}
	rootLink := filepath.Join(base, "root-link")
	if err := os.Symlink(target, rootLink); err != nil {
		t.Fatal(err)
	}
	if err := prepareNacosCacheDir(rootLink); err == nil {
		t.Fatal("缓存根目录为符号链接时应拒绝")
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Fatalf("根链接被拒绝时目标权限应保持原值: mode=%o", fi.Mode().Perm())
	}

	root2 := filepath.Join(base, "root2")
	if err := os.Mkdir(root2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root2, "config")); err != nil {
		t.Fatal(err)
	}
	if err := prepareNacosCacheDir(root2); err == nil {
		t.Fatal("缓存 config 子目录为符号链接时应拒绝")
	}
	fi, err = os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Fatalf("子链接被拒绝时目标权限应保持原值: mode=%o", fi.Mode().Perm())
	}
}

func TestPrepareNacosCacheDirClearsExistingCache(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	sub := filepath.Join(root, "config")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(sub, "stale-cache-file")
	if err := os.WriteFile(stale, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := prepareNacosCacheDir(root); err != nil {
		t.Fatalf("prepareNacosCacheDir error: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("旧缓存文件应被清理，err = %v", err)
	}
}

func captureOutput(t *testing.T, fn func()) string {
	t.Helper()
	oldStdout, oldStderr := os.Stdout, os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = w, w
	defer func() {
		os.Stdout, os.Stderr = oldStdout, oldStderr
	}()
	fn()
	_ = w.Close()
	out, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestNacosClientConfigUsesDiscardLoggerThroughSDK(t *testing.T) {
	cfg := newNacosClientConfig("ns", "user", "pass")
	dir := t.TempDir()
	cfg.CacheDir = filepath.Join(dir, "cache")
	cfg.LogDir = filepath.Join(dir, "log")
	if err := os.MkdirAll(cfg.CacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := nacoslogger.GetLogger()
	t.Cleanup(func() {
		_ = nacoslogger.InitLogger(nacoslogger.Config{CustomLogger: old})
	})

	badDir := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(badDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var createErr error
	out := captureOutput(t, func() {
		_, createErr = clients.CreateConfigClient(map[string]interface{}{
			"serverConfigs": []constant.ServerConfig{{IpAddr: "127.0.0.1", Port: 1, Scheme: "http"}},
			"clientConfig":  cfg,
		})
		cache.WriteConfigToFile("probe", badDir, "SENSITIVE_CONFIG_MARKER")
		nacoslogger.GetLogger().Errorf("sensitive %s", "SENSITIVE_CONFIG_MARKER")
	})
	if createErr != nil {
		t.Fatalf("CreateConfigClient error: %v", createErr)
	}
	if strings.Contains(out, "SENSITIVE_CONFIG_MARKER") {
		t.Fatalf("SDK 缓存写入失败日志不应包含配置内容: %q", out)
	}
	_ = filepath.WalkDir(cfg.LogDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr == nil && strings.Contains(string(data), "SENSITIVE_CONFIG_MARKER") {
			t.Fatalf("SDK 日志文件 %s 不应包含配置内容", path)
		}
		return nil
	})
}

func TestPrepareNacosCacheDirFailsWhenParentIsFile(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "file")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareNacosCacheDir(filepath.Join(parent, "cache")); err == nil {
		t.Fatal("缓存目录不可创建时应返回错误")
	}
}

func TestGetConfigFromNacosDoesNotFallBackToStaleCache(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	staleDir := filepath.Join("data", "configCache", "config")
	if err := os.MkdirAll(staleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(staleDir, util.GetConfigCacheKey("cfg", "GROUP", "ns"))
	if err := os.WriteFile(stale, []byte("stale config"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EgConf, "127.0.0.1:1?dataId=cfg&group=GROUP&namespace=ns&username=u&password=p")

	if _, err := getConfigFromNacos(EgConf); err == nil {
		t.Fatal("Nacos 不可达时不应回退旧缓存成功")
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("拉取前应清理旧缓存，err = %v", err)
	}
}

func TestLoadConfigContentNacosFailureDoesNotUseLocal(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll("config", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("config", "conf.yaml"), []byte("jwt:\n  key: local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EgConf, "127.0.0.1:1?dataId=cfg&username=u&password=p")

	_, err := loadConfigContent()
	if err == nil || !strings.Contains(err.Error(), "Nacos") {
		t.Fatalf("显式配置 Nacos 失败时不应回退本地配置，err = %v", err)
	}
}
