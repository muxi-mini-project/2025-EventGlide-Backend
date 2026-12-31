package config

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nacos-group/nacos-sdk-go/v2/clients"
	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	"github.com/raiki02/EG/pkg/encrypt"
)

// TestNacosSDKIntegration tests the actual application configuration loader
// using disposable data on an authenticated, isolated Nacos instance.
//
// NACOS_INTEGRATION_ADDR must be a loopback host:port; its gRPC endpoint
// must be reachable at port+1000. Pre-create a dedicated test namespace.
func TestNacosSDKIntegration(t *testing.T) {
	addr := os.Getenv("NACOS_INTEGRATION_ADDR")
	if addr == "" {
		t.Skip("set NACOS_INTEGRATION_ADDR, NACOS_INTEGRATION_NAMESPACE, NACOS_INTEGRATION_USERNAME and NACOS_INTEGRATION_PASSWORD")
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("integration address must be 127.0.0.1:<port>")
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		t.Fatal("invalid integration port")
	}
	namespace := os.Getenv("NACOS_INTEGRATION_NAMESPACE")
	username := os.Getenv("NACOS_INTEGRATION_USERNAME")
	password := os.Getenv("NACOS_INTEGRATION_PASSWORD")
	if namespace == "" || namespace == "public" || username == "" || password == "" {
		t.Fatal("provide a dedicated non-public namespace and integration credentials")
	}

	// Isolate the SDK's relative cache and log directories and all fallback files.
	t.Chdir(t.TempDir())
	t.Cleanup(func() { encrypt.SetKey("") })
	t.Setenv(LocalConfPathEnv, "")

	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	suffix := hex.EncodeToString(nonce[:])
	group := "DOT_SDK_EVENTGLIDE_" + suffix
	fixture, err := clients.NewConfigClient(vo.NacosClientParam{
		ServerConfigs: []constant.ServerConfig{{IpAddr: host, Port: port, Scheme: "http"}},
		ClientConfig: &constant.ClientConfig{
			NamespaceId:         namespace,
			Username:            username,
			Password:            password,
			TimeoutMs:           5000,
			NotLoadCacheAtStart: true,
			CacheDir:            t.TempDir(),
			LogDir:              t.TempDir(),
		},
	})
	if err != nil {
		t.Fatalf("create fixture client: %v", err)
	}
	t.Cleanup(fixture.CloseClient)

	setDSN := func(dataID, dataGroup string) {
		query := url.Values{
			"namespace": {namespace},
			"username":  {username},
			"password":  {password},
			"group":     {dataGroup},
			"dataId":    {dataID},
		}
		t.Setenv(EgConf, addr+"?"+query.Encode())
	}

	configWith := func(jwt, effect string) string {
		return "jwt:\n  key: " + jwt + strings.Repeat("-synthetic", 4) + "\nmysql:\n  connMaxLifetime: 1h\npiiKey: integration-pii-key\nauditor:\n  region: http://localhost:8080/api/v1\n  apiKey: synthetic-integration-key\n  effect: " + effect + "\n"
	}
	publish := func(dataID, dataGroup, content string) {
		param := vo.ConfigParam{DataId: dataID, Group: dataGroup, Content: content}
		t.Cleanup(func() {
			if ok, err := fixture.DeleteConfig(param); err != nil || !ok {
				t.Errorf("delete integration fixture: success=%t error=%v", ok, err)
			}
		})
		if ok, err := fixture.PublishConfig(param); err != nil || !ok {
			t.Fatalf("publish integration fixture: success=%t error=%v", ok, err)
		}
	}
	check := func(jwt, activity, post string) {
		t.Helper()
		c := InitConf()
		if c == nil || c.JWT.Key != jwt+strings.Repeat("-synthetic", 4) || c.Mysql.ConnMaxLifetime != time.Hour ||
			c.Auditor.ActivityMode() != activity || c.Auditor.PostMode() != post {
			t.Fatal("loaded application config does not match the test fixture")
		}
	}

	// The explicit group and legacy scalar auditor.effect must still work.
	dataID := "eventglide-" + suffix + ".yaml"
	publish(dataID, group, configWith("explicit-group", "slow"))
	setDSN(dataID, group)
	check("explicit-group", EffectSlow, EffectFast)

	// An omitted group defaults to DEFAULT_GROUP, with an independent fixture.
	defaultID := "eventglide-default-" + suffix + ".yaml"
	publish(defaultID, "DEFAULT_GROUP", configWith("default-group", "{activity: fast, post: slow}"))
	setDSN(defaultID, "")
	check("default-group", EffectFast, EffectSlow)

	// Explicitly configured Nacos must never fall back to local files.
	setDSN("eventglide-missing-"+suffix+".yaml", group)
	if _, err := getConfigFromNacos(EgConf); err == nil {
		t.Fatal("missing configuration did not return an error")
	}
	localFile := filepath.Join(t.TempDir(), "fallback.yaml")
	if err := os.WriteFile(localFile, []byte(configWith("fallback", "slow")), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(LocalConfPathEnv, localFile)
	if _, err := loadConfigContent(); err == nil {
		t.Fatal("explicit Nacos failure silently fell back")
	}
	t.Setenv(EgConf, "")
	check("fallback", EffectSlow, EffectFast)
}
