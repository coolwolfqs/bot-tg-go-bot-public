package controlapi

// R116：GET /control/v1/health 的 data.build（additive；未注入时省略）。

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

func healthEnvelope(t *testing.T, s *Server) map[string]any {
	t.Helper()
	resp := request(t, s, http.MethodGet, "/control/v1/health", nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("health=%d %s", resp.Code, resp.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatalf("health 响应不是合法 JSON: %v", err)
	}
	return payload
}

// 未注入时必须**完全省略** build（不输出空对象/unknown 占位），旧行为零影响。
func TestHealthOmitsBuildWhenNotInjected(t *testing.T) {
	s := setupServer(t)
	ResetComponentHealthForTest()
	resetBuildInfoForTest()
	t.Cleanup(resetBuildInfoForTest)

	payload := healthEnvelope(t, s)
	data, ok := payload["data"].(map[string]any)
	if !ok {
		t.Fatalf("health 缺少 data 对象: %+v", payload)
	}
	if _, present := data["build"]; present {
		t.Fatalf("未注入时不得出现 build 字段: %+v", data["build"])
	}
	// 既有字段与 ok 语义不变（部署门禁依赖 "ok":true）。
	if data["ok"] != true {
		t.Fatalf("ok 语义被改变: %+v", data["ok"])
	}
	for _, key := range []string{"generatedAt", "service", "contract", "checks"} {
		if _, present := data[key]; !present {
			t.Fatalf("既有字段 %s 丢失: %+v", key, data)
		}
	}
	raw := request(t, s, http.MethodGet, "/control/v1/health", nil).Body.String()
	if !strings.Contains(raw, `"ok":true`) {
		t.Fatalf("部署门禁依赖的 \"ok\":true 未出现: %s", raw)
	}
}

// 注入后 build 必须逐字段回显；sha256/module 为空时省略该子字段（不让 health 失败）。
func TestHealthIncludesInjectedBuild(t *testing.T) {
	s := setupServer(t)
	ResetComponentHealthForTest()
	resetBuildInfoForTest()
	t.Cleanup(resetBuildInfoForTest)

	SetBuildInfo(BuildInfo{
		Version:   "R116",
		Revision:  "0123456789abcdef0123456789abcdef01234567",
		SHA256:    strings.Repeat("a", 64),
		GoVersion: "go1.23.4",
		Modified:  false,
		Module:    "tg-go-bot",
	})

	payload := healthEnvelope(t, s)
	data := payload["data"].(map[string]any)
	build, ok := data["build"].(map[string]any)
	if !ok {
		t.Fatalf("注入后应出现 build 对象: %+v", data)
	}
	if build["version"] != "R116" || build["revision"] != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("build 版本字段不匹配: %+v", build)
	}
	if build["sha256"] != strings.Repeat("a", 64) || build["goVersion"] != "go1.23.4" || build["module"] != "tg-go-bot" {
		t.Fatalf("build 子字段不匹配: %+v", build)
	}
	if build["modified"] != false {
		t.Fatalf("modified 应为 bool false: %+v", build["modified"])
	}
	if data["ok"] != true {
		t.Fatalf("注入 build 不得影响 ok: %+v", data["ok"])
	}
}

// 无法哈希（sha256 为空）时省略 sha256 子字段，health 仍然成功。
func TestHealthOmitsEmptyBuildSubfields(t *testing.T) {
	s := setupServer(t)
	ResetComponentHealthForTest()
	resetBuildInfoForTest()
	t.Cleanup(resetBuildInfoForTest)

	SetBuildInfo(BuildInfo{Version: "R116", Revision: "deadbeef", Modified: true})
	payload := healthEnvelope(t, s)
	build := payload["data"].(map[string]any)["build"].(map[string]any)
	if _, present := build["sha256"]; present {
		t.Fatalf("sha256 为空时应省略: %+v", build)
	}
	if _, present := build["module"]; present {
		t.Fatalf("module 为空时应省略: %+v", build)
	}
	if build["modified"] != true {
		t.Fatalf("modified=true 应回显: %+v", build)
	}
}

// 契约（C2 消费方）：data.build.version / data.build.revision 必须是非空短 token
// （控制台 cleanToken 拒绝空白/控制字符/超长）。
func TestHealthBuildTokensAreConsoleSafe(t *testing.T) {
	s := setupServer(t)
	ResetComponentHealthForTest()
	resetBuildInfoForTest()
	t.Cleanup(resetBuildInfoForTest)
	SetBuildInfo(BuildInfo{Version: "R116", Revision: strings.Repeat("f", 40), Modified: false})

	build := healthEnvelope(t, s)["data"].(map[string]any)["build"].(map[string]any)
	for _, key := range []string{"version", "revision"} {
		value, _ := build[key].(string)
		if value == "" || len(value) > 64 || strings.ContainsAny(value, " \t\n\r") {
			t.Fatalf("build.%s 不是控制台可用 token: %q", key, value)
		}
	}
}

// TestHealthBuildResponseShape 打印一次**真实 HTTP 响应**（经真实 mux/handler/auth），
// 供发布前在 61 上做 staging 对照 `--version`：可用 STAGING_BUILD_* 覆盖样例值，
// 把真实二进制的自述原样注入后打印 JSON 片段。
func TestHealthBuildResponseShape(t *testing.T) {
	s := setupServer(t)
	resetBuildInfoForTest()
	t.Cleanup(resetBuildInfoForTest)

	sample := BuildInfo{
		Version:   "R116",
		Revision:  strings.Repeat("0", 40),
		SHA256:    strings.Repeat("0", 64),
		GoVersion: "go1.23.4",
		Modified:  false,
		Module:    "tg-go-bot",
	}
	for key, target := range map[string]*string{
		"STAGING_BUILD_VERSION":   &sample.Version,
		"STAGING_BUILD_REVISION":  &sample.Revision,
		"STAGING_BUILD_SHA256":    &sample.SHA256,
		"STAGING_BUILD_GOVERSION": &sample.GoVersion,
		"STAGING_BUILD_MODULE":    &sample.Module,
	} {
		if v := os.Getenv(key); v != "" {
			*target = v
		}
	}
	if os.Getenv("STAGING_BUILD_MODIFIED") == "true" {
		sample.Modified = true
	}
	SetBuildInfo(sample)

	resp := request(t, s, http.MethodGet, "/control/v1/health", nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("health=%d", resp.Code)
	}
	body := resp.Body.String()
	var payload struct {
		Data struct {
			OK    bool       `json:"ok"`
			Build *BuildInfo `json:"build"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("health 响应不是合法 JSON: %v", err)
	}
	if payload.Data.Build == nil || payload.Data.Build.Version != sample.Version ||
		payload.Data.Build.Revision != sample.Revision || payload.Data.Build.SHA256 != sample.SHA256 {
		t.Fatalf("真实响应中的 build 与注入值不一致: %+v vs %+v", payload.Data.Build, sample)
	}
	if !payload.Data.OK || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("部署门禁依赖的 \"ok\":true 未出现: %s", body)
	}
	t.Logf("REAL_HEALTH_RESPONSE=%s", body)
}
