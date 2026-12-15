package config

import (
	"bytes"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/joho/godotenv"

	"github.com/nacos-group/nacos-sdk-go/clients"
	"github.com/nacos-group/nacos-sdk-go/common/constant"
	"github.com/nacos-group/nacos-sdk-go/vo"
	"github.com/raiki02/EG/pkg/encrypt"
	"github.com/spf13/viper"
)

type Conf struct {
	Mysql        MysqlConf    `yaml:"mysql"`
	Redis        RedisConf    `yaml:"redis"`
	JWT          JwtConf      `yaml:"jwt"`
	Imgbed       ImgbedConf   `yaml:"imgbed"`
	Auditor      AuditorConf  `yaml:"auditor"`
	Kafka        KafkaConf    `yaml:"kafka"`
	Log          LogConf      `yaml:"log"`
	ShenlongConf ShenlongConf `yaml:"shenlongConf"`
	PIIKey       string       `yaml:"piiKey"`
}

type MysqlConf struct {
	DSN             string        `yaml:"dsn"`
	MaxIdleConns    int           `yaml:"maxIdleConns"`
	MaxOpenConns    int           `yaml:"maxOpenConns"`
	ConnMaxLifetime time.Duration `yaml:"connMaxLifetime"`
	ConnMaxIdleTime time.Duration `yaml:"connMaxIdleTime"`
}

type RedisConf struct {
	Addr     string `yaml:"addr"`
	Password string `yaml:"password"`
}

type JwtConf struct {
	Key string `yaml:"key"`
	Ttl int    `yaml:"ttl"`
}

type ImgbedConf struct {
	AccessKey      string `yaml:"accessKey"`
	SecretKey      string `yaml:"secretKey"`
	Bucket         string `yaml:"bucket"`
	ImgURL         string `yaml:"imgUrl"`
	DefaultAvatar1 string `yaml:"defaultAvatar1"`
}

type AuditorConf struct {
	Region      string        `yaml:"region"`
	HookURL     string        `yaml:"hookUrl"`
	ApiKey      string        `yaml:"apiKey"`
	WebHookPath string        `yaml:"webhookPath"`
	Effect      AuditorEffect `yaml:"effect"`
	MaxResubmit int           `yaml:"maxResubmit"`
}

// AuditorEffect 审核生效模式。活动与帖子分别配置，缺省子项各按默认：
//
//	auditor:
//	  effect:
//	    activity: slow            # 未配置按 slow（先审后发）
//	    post: fast                # 未配置按 fast（先发后审）
//
// 兼容只写一个标量的旧配置 effect: slow，此时该值**只作用于活动**：帖子继续按默认
// 先发后审。这样老配置升级后不会把帖子静默切成先审后发（帖子免审核时代的口径是立即可见），
// 要改帖子策略必须显式写 post 子项。
type AuditorEffect struct {
	Activity string `yaml:"activity"`
	Post     string `yaml:"post"`
}

// DefaultMaxResubmit 未配置或配置非法时的重新送审次数上限。
const DefaultMaxResubmit = 5

// ResubmitLimit 返回生效的重新送审次数上限：非正值按默认值处理，
// 避免误配 0/负数导致用户无法重新送审。
func (c AuditorConf) ResubmitLimit() int {
	if c.MaxResubmit <= 0 {
		return DefaultMaxResubmit
	}
	return c.MaxResubmit
}

// 审核生效模式取值。
const (
	EffectFast = "fast" // 先发后审
	EffectSlow = "slow" // 先审后发
)

// ActivityMode 归一化活动审核模式：只有显式配置为 fast 才先发后审，其余一律按 slow 先审后发。
// 未配置或拼写错误时 fail-closed：宁可让未过审内容少曝光，也不能把它放给普通访客。
func (c AuditorConf) ActivityMode() string {
	return normalizeEffect(c.Effect.Activity, EffectSlow)
}

// PostMode 归一化帖子审核模式：只读 effect.post，未配置或拼写错误时按 fast 先发后审
// （帖子以尽快可见为先，审核结论由回调下发、驳回即下架），显式配置为 slow 才改为先审后发。
func (c AuditorConf) PostMode() string {
	return normalizeEffect(c.Effect.Post, EffectFast)
}

// normalizeEffect 只把 fast/slow 认作有效取值，其余一律回退到该类内容的默认模式。
func normalizeEffect(v, fallback string) string {
	if v == EffectFast || v == EffectSlow {
		return v
	}
	return fallback
}

// effectDecodeHook 让 auditor.effect 的标量旧写法展开成 {activity}：
// 标量只作用于活动，帖子继续读自己的子项（缺省按 fast），避免老配置升级后
// 把帖子静默切成先审后发。映射写法原样放行，交给结构体字段匹配。
// viper 走 mapstructure 解析，默认不会把标量塞进结构体，故在解析阶段拦一层。
func effectDecodeHook(_ reflect.Type, target reflect.Type, data any) (any, error) {
	if target != reflect.TypeOf(AuditorEffect{}) {
		return data, nil
	}
	switch v := data.(type) {
	case string:
		return map[string]any{"activity": v}, nil
	case map[string]any, map[any]any:
		return data, nil
	default:
		// 非字符串标量（如 effect: 1）按非法取值处理，交给归一化回退默认，
		// 不让整份配置解析失败导致服务起不来。
		return map[string]any{"activity": fmt.Sprint(data)}, nil
	}
}

// stringToWeakSliceHookFunc 与 viper 的默认钩子等价：目标类型只要是切片，
// 就把字符串按分隔符拆开。mapstructure 自带的 StringToSliceHookFunc 只认 []string，
// 直接拿它替换默认钩子会让 []int 之类的字段解析失败。
func stringToWeakSliceHookFunc(sep string) mapstructure.DecodeHookFunc {
	return func(f reflect.Type, t reflect.Type, data any) (any, error) {
		if f.Kind() != reflect.String || t.Kind() != reflect.Slice {
			return data, nil
		}
		raw := data.(string)
		if raw == "" {
			return []string{}, nil
		}
		return strings.Split(raw, sep), nil
	}
}

// decodeConf 是 viper 解析配置的唯一入口：除常规字段外还要带 auditor.effect 的兼容钩子。
// 自定义钩子会整体顶掉 viper 的默认钩子，故需把默认的时长/弱切片转换显式串上。
func decodeConf(v *viper.Viper, out any) error {
	return v.Unmarshal(out, viper.DecodeHook(mapstructure.ComposeDecodeHookFunc(
		effectDecodeHook,
		mapstructure.StringToTimeDurationHookFunc(),
		stringToWeakSliceHookFunc(","),
	)))
}

type KafkaConf struct {
	Addr string `yaml:"addr"`
}

type LogConf struct {
	Path       string `yaml:"path"`
	MaxSize    int    `yaml:"maxSize"`
	MaxBackups int    `yaml:"maxBackups"`
	MaxAge     int    `yaml:"maxAge"`
	Compress   bool   `yaml:"compress"`
}

type ShenlongConf struct {
	API      string `yaml:"api"`
	Interval int    `yaml:"interval"`
	Retry    int    `yaml:"retry"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

const (
	EgConf           = "EVENTGLIDE_NACOS_CONF"
	LocalConfPathEnv = "EVENTGLIDE_LOCAL_CONF"
)

// loadConfigContent 显式配置了 Nacos 时失败即中止，避免静默回退到可能过期的本地配置；
// 未配置 Nacos 时才读取本地配置文件。
func loadConfigContent() (string, error) {
	if os.Getenv(EgConf) != "" {
		content, err := getConfigFromNacos(EgConf)
		if err != nil {
			return "", fmt.Errorf("Nacos 配置读取失败: %w", err)
		}
		return content, nil
	}
	content, err := readLocalConfig()
	if err != nil {
		return "", fmt.Errorf("无法读取本地配置: %w", err)
	}
	return content, nil
}

func InitConf() *Conf {
	var _ = godotenv.Load()
	content, err := loadConfigContent()
	if err != nil {
		log.Fatal(err)
		return nil
	}

	v := viper.New()
	v.SetConfigType("yaml")

	if err = v.ReadConfig(bytes.NewBufferString(content)); err != nil {
		log.Fatal("配置文件解析失败:", err)
		return nil
	}

	var eg Conf
	err = decodeConf(v, &eg)
	if err != nil {
		log.Fatal(err)
		return nil
	}

	// 归一化会把非法取值静默换成默认模式，启动时显式告警，避免配错而无人察觉。
	for _, item := range []struct{ key, value, fallback string }{
		{"auditor.effect.activity", eg.Auditor.Effect.Activity, EffectSlow},
		{"auditor.effect.post", eg.Auditor.Effect.Post, EffectFast},
	} {
		if item.value != "" && item.value != EffectFast && item.value != EffectSlow {
			log.Printf("%s = %q 非法，按 %s 处理", item.key, item.value, item.fallback)
		}
	}

	if err := validateConfSecrets(&eg); err != nil {
		log.Fatalf("配置密钥校验失败: %v", err)
		return nil
	}

	encrypt.SetKey(eg.PIIKey)
	if err := encrypt.ValidateKey(); err != nil {
		log.Fatalf("PII 加密密钥校验失败: %v", err)
		return nil
	}

	return &eg
}

// minSecretLen 是签名/加密密钥的最小长度（字节），低于该长度视为弱密钥。
const minSecretLen = 32

// secretPlaceholders 是示例配置与历史默认值，出现在真实配置中说明仍在使用公开密钥。
var secretPlaceholders = map[string]struct{}{
	"secret-key-for-jwt":      {},
	"your-pii-encryption-key": {},
	"muxi-secret-key":         {},
	"apiKey":                  {},
}

// validateConfSecrets 启动时校验关键密钥强度，拒绝静默以占位符或弱密钥运行。
func validateConfSecrets(c *Conf) error {
	if err := validateSecret("jwt.key", c.JWT.Key, minSecretLen); err != nil {
		return err
	}
	piiKey := c.PIIKey
	if piiKey == "" {
		piiKey = os.Getenv(encrypt.EnvKey)
	}
	if err := validateSecret("piiKey", piiKey, minSecretLen); err != nil {
		return fmt.Errorf("%w；轮换 piiKey 前需先迁移历史真名密文，否则既有数据无法解密", err)
	}
	if strings.TrimSpace(c.Auditor.Region) == "" {
		return fmt.Errorf("auditor.region 不能为空，审核 SDK 启动需要有效的服务地址")
	}
	apiKey := strings.TrimSpace(c.Auditor.ApiKey)
	if apiKey == "" {
		return fmt.Errorf("auditor.apiKey 不能为空，审核 SDK 启动需要有效密钥")
	}
	if _, bad := secretPlaceholders[apiKey]; bad {
		return fmt.Errorf("auditor.apiKey 仍为示例占位符，必须替换为真实密钥")
	}
	return nil
}

func validateSecret(name, value string, minLen int) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fmt.Errorf("%s 不能为空或全空白", name)
	}
	if _, bad := secretPlaceholders[trimmed]; bad {
		return fmt.Errorf("%s 仍为示例占位符，必须替换为随机密钥", name)
	}
	if len(trimmed) < minLen {
		return fmt.Errorf("%s 长度不足 %d 字节（当前 %d）", name, minLen, len(trimmed))
	}
	return nil
}

const nacosCacheDir = "./data/configCache"

func getConfigFromNacos(env string) (string, error) {
	server, port, namespace, user, pass, group, dataId, scheme, err := parseNacosDSN(env)
	if err != nil {
		return "", err
	}

	if group == "" {
		group = "DEFAULT_GROUP"
	}
	if dataId == "" {
		return "", fmt.Errorf("nacos dataId is empty in %s", env)
	}

	serverConfigs := []constant.ServerConfig{
		{
			IpAddr: server,
			Port:   port,
			Scheme: scheme,
		},
	}

	// 缓存目录与其中的配置文件仅当前用户可访问，避免配置明文被其他本地用户读取。
	// 拉取前先验证真实缓存子目录和已有文件可安全读写，失败则拒绝使用该路径。
	if err := prepareNacosCacheDir(nacosCacheDir); err != nil {
		return "", fmt.Errorf("nacos cache dir unsafe: %w", err)
	}

	clientConfig := newNacosClientConfig(namespace, user, pass)

	configClient, err := clients.CreateConfigClient(map[string]interface{}{
		"serverConfigs": serverConfigs,
		"clientConfig":  clientConfig,
	})
	if err != nil {
		return "", fmt.Errorf("nacos client init failed: %w", err)
	}

	content, err := configClient.GetConfig(vo.ConfigParam{
		DataId: dataId,
		Group:  group,
	})
	if err != nil {
		return "", fmt.Errorf("nacos get config failed: %w", err)
	}

	if err := restrictCachePerms(nacosCacheDir); err != nil {
		return "", fmt.Errorf("nacos cache perms failed: %w", err)
	}

	if strings.TrimSpace(content) == "" {
		return "", fmt.Errorf("nacos returned empty config content")
	}
	return content, nil
}

// discardNacosLogger 丢弃 Nacos SDK 日志，避免 SDK 在缓存写入失败时打印完整配置内容。
type discardNacosLogger struct{}

func (discardNacosLogger) Info(...interface{})  {}
func (discardNacosLogger) Warn(...interface{})  {}
func (discardNacosLogger) Error(...interface{}) {}
func (discardNacosLogger) Debug(...interface{}) {}

func (discardNacosLogger) Infof(string, ...interface{})  {}
func (discardNacosLogger) Warnf(string, ...interface{})  {}
func (discardNacosLogger) Errorf(string, ...interface{}) {}
func (discardNacosLogger) Debugf(string, ...interface{}) {}

// newNacosClientConfig 必须把丢弃日志器放进 ClientConfig.CustomLogger：
// CreateConfigClient 内部会以该字段重新调用 logger.InitLogger，仅改全局 logger 会被覆盖。
func newNacosClientConfig(namespace, user, pass string) constant.ClientConfig {
	return constant.ClientConfig{
		NamespaceId:         namespace,
		Username:            user,
		Password:            pass,
		TimeoutMs:           5000,
		NotLoadCacheAtStart: true,
		CacheDir:            nacosCacheDir,
		CustomLogger:        discardNacosLogger{},
	}
}

// prepareNacosCacheDir 校验并准备 Nacos 真实缓存目录（root/config），拒绝符号链接与非目录，
// 清理旧缓存文件避免 SDK 在远端失败时回退旧配置，并探测目录可写。
func prepareNacosCacheDir(root string) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("create cache dir: %w", err)
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return fmt.Errorf("cache root 不是真实目录: %s", root)
	}

	cacheSub := filepath.Join(root, "config")
	subInfo, err := os.Lstat(cacheSub)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		if err := os.Mkdir(cacheSub, 0o700); err != nil {
			return fmt.Errorf("create cache subdir: %w", err)
		}
	} else if subInfo.Mode()&os.ModeSymlink != 0 || !subInfo.IsDir() {
		return fmt.Errorf("cache subdir 不是真实目录: %s", cacheSub)
	}

	if err := restrictCachePerms(root); err != nil {
		return err
	}

	// 清理旧缓存，确保远端拉取失败时 SDK 无法从本地缓存读回过期配置。
	entries, err := os.ReadDir(cacheSub)
	if err != nil {
		return fmt.Errorf("read cache subdir failed: %w", err)
	}
	for _, entry := range entries {
		p := filepath.Join(cacheSub, entry.Name())
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("缓存子目录包含非常规文件: %s", p)
		}
		if err := os.Remove(p); err != nil {
			return fmt.Errorf("清理旧缓存失败 %s: %w", p, err)
		}
	}

	for _, dir := range []string{root, cacheSub} {
		f, err := os.CreateTemp(dir, ".probe-*")
		if err != nil {
			return fmt.Errorf("cache dir 不可写 %s: %w", dir, err)
		}
		name := f.Name()
		if err := f.Close(); err != nil {
			return err
		}
		if err := os.Remove(name); err != nil {
			return fmt.Errorf("cleanup cache probe 失败: %w", err)
		}
	}
	return nil
}

// restrictCachePerms 收紧 Nacos 本地缓存目录与文件权限（目录 0700、文件 0600），
// 明确拒绝符号链接、非常规文件以及非当前用户属主的路径，避免 chmod 跟随链接或修改他人文件。
func restrictCachePerms(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("缓存根路径不安全（符号链接或非目录）: %s", root)
	}
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("拒绝符号链接缓存路径: %s", path)
		}
		if err := checkCacheOwner(info, path); err != nil {
			return err
		}
		if info.IsDir() {
			return os.Chmod(path, 0o700)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("拒绝非常规文件缓存路径: %s", path)
		}
		return os.Chmod(path, 0o600)
	})
}

func parseNacosDSN(env string) (server string, port uint64, ns, user, pass, group, dataId, scheme string, err error) {
	dsn := os.Getenv(env)
	if strings.TrimSpace(dsn) == "" {
		err = fmt.Errorf("%s 环境变量未设置或为空白", env)
		return
	}

	parts := strings.SplitN(dsn, "?", 2)
	host := parts[0]
	if host == "" {
		err = fmt.Errorf("%s 环境变量格式错误：缺少 host", env)
		return
	}
	params := url.Values{}

	if len(parts) == 2 {
		var parseErr error
		params, parseErr = url.ParseQuery(parts[1])
		if parseErr != nil {
			err = fmt.Errorf("%s 环境变量查询参数格式错误", env)
			return
		}
	}

	hostParts := strings.Split(host, ":")
	server = hostParts[0]
	if server == "" {
		err = fmt.Errorf("%s 环境变量格式错误：缺少 server", env)
		return
	}
	if len(hostParts) > 1 {
		p, convErr := strconv.Atoi(hostParts[1])
		if convErr != nil || p <= 0 {
			err = fmt.Errorf("%s 环境变量端口非法: %s", env, hostParts[1])
			return
		}
		port = uint64(p)
	} else {
		port = 8848
	}

	ns = params.Get("namespace")
	if ns == "" {
		ns = "public"
	}

	user = params.Get("username")
	pass = params.Get("password")
	group = params.Get("group")
	dataId = params.Get("dataId")
	rawSchemes, hasScheme := params["scheme"]
	if !hasScheme {
		scheme = "http"
	} else if len(rawSchemes) != 1 || strings.TrimSpace(rawSchemes[0]) == "" {
		err = fmt.Errorf("%s 环境变量 scheme 为空或存在歧义", env)
		return
	} else {
		scheme = strings.ToLower(strings.TrimSpace(rawSchemes[0]))
	}
	if scheme != "http" && scheme != "https" {
		err = fmt.Errorf("%s 环境变量 scheme 非法（只支持 http/https）", env)
		return
	}
	return
}

func readLocalConfig() (string, error) {
	candidates := make([]string, 0, 4)
	if p := strings.TrimSpace(os.Getenv(LocalConfPathEnv)); p != "" {
		candidates = append(candidates, p)
	}
	// 不回退到 conf-example.yaml：示例里是公开占位密钥，静默用它会以已知密钥对外服务。
	candidates = append(candidates,
		"./config/conf.yaml",
		"./config/conf1.yaml",
	)

	var errs []string
	for _, path := range candidates {
		content, err := os.ReadFile(path)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", path, err))
			continue
		}
		if strings.TrimSpace(string(content)) == "" {
			errs = append(errs, fmt.Sprintf("%s: empty file", path))
			continue
		}
		log.Printf("使用本地配置文件: %s", path)
		return string(content), nil
	}

	return "", fmt.Errorf("all local config candidates failed: %s", strings.Join(errs, "; "))
}
