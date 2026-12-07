package config

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestProfileFilesSplitApolloAndRedis(t *testing.T) {
	dir := repoConfigDir(t)
	testProps, err := loadYAML(filepath.Join(dir, "application-test-ali.yml"))
	if err != nil {
		t.Fatal(err)
	}
	prodProps, err := loadYAML(filepath.Join(dir, "application-prod-ali.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if testProps["app.id"] != "multica" || prodProps["app.id"] != "multica" {
		t.Fatalf("app id = %q / %q", testProps["app.id"], prodProps["app.id"])
	}
	if testProps["apollo.meta"] != "http://172.30.10.48:8080" {
		t.Fatalf("test meta = %q", testProps["apollo.meta"])
	}
	if prodProps["apollo.meta"] != "http://confcenter.spellso.com" {
		t.Fatalf("prod meta = %q", prodProps["apollo.meta"])
	}
	if testProps["apollo.bootstrap.namespaces"] != "application" || prodProps["apollo.bootstrap.namespaces"] != "application" {
		t.Fatalf("namespaces = %q / %q", testProps["apollo.bootstrap.namespaces"], prodProps["apollo.bootstrap.namespaces"])
	}
	if testProps["redis.host"] != "172.30.11.78" || testProps["redis.port"] != "6379" || testProps["redis.password"] != "" || testProps["redis.db"] != "0" {
		t.Fatalf("test redis = %#v", testProps)
	}
	if _, ok := prodProps["redis.host"]; ok {
		t.Fatalf("prod file must not contain redis.host, got %q", prodProps["redis.host"])
	}
}

func TestRedisURLUsesEmptyPassword(t *testing.T) {
	got, err := redisURL(map[string]string{
		"redis.host": "172.30.11.78",
		"redis.port": "6379",
		"redis.db":   "0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "redis://172.30.11.78:6379/0" {
		t.Fatalf("url = %q", got)
	}
}

func TestApplyProfileLetsApolloReplaceFileRedis(t *testing.T) {
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/services/config":
			_, _ = w.Write([]byte(`[{"homepageUrl":"http://config.internal"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer meta.Close()
	configService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/configs/multica/default/application" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"configurations":{"redis.host":"10.1.1.1","redis.port":"6379","redis.password":"","redis.db":"0"}}`))
	}))
	defer configService.Close()
	// The meta response points at this test server. Rewrite the homepage to the actual URL.
	meta.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"homepageUrl":"` + configService.URL + `"}]`))
	})

	dir := t.TempDir()
	body := "app:\n  id: multica\napollo:\n  meta: " + meta.URL + "\n  bootstrap:\n    enabled: true\n    namespaces: application\nredis:\n  host: 172.30.11.78\n  port: 6379\n  password: \"\"\n  db: 0\n"
	if err := os.WriteFile(filepath.Join(dir, "application-test-ali.yml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REDIS_URL", "")
	if err := ApplyProfile("test-ali", dir); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("REDIS_URL"); got != "redis://10.1.1.1:6379/0" {
		t.Fatalf("REDIS_URL = %q", got)
	}
}

func TestProdProfileRefusesStartWithoutApolloRedis(t *testing.T) {
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer meta.Close()
	dir := t.TempDir()
	body := "app:\n  id: multica\napollo:\n  meta: " + meta.URL + "\n  bootstrap:\n    enabled: true\n    namespaces: application\n"
	if err := os.WriteFile(filepath.Join(dir, "application-prod-ali.yml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REDIS_URL", "")
	if err := ApplyProfile("prod-ali", dir); err == nil {
		t.Fatal("expected prod start to fail when Apollo has no redis.host")
	}
}

func TestApplyProfileCopiesOperatorKeysFromApollo(t *testing.T) {
	for _, key := range []string{"MULTICA_APP_URL", "CORS_ALLOWED_ORIGINS", "MULTICA_LARK_SECRET_KEY", "S3_BUCKET"} {
		t.Setenv(key, "")
	}
	configService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"configurations":{"MULTICA_APP_URL":"http://app.example","CORS_ALLOWED_ORIGINS":"http://app.example","MULTICA_LARK_SECRET_KEY":"a2V5","S3_BUCKET":"uploads"}}`))
	}))
	defer configService.Close()
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"homepageUrl":"` + configService.URL + `"}]`))
	}))
	defer meta.Close()

	dir := t.TempDir()
	body := "app:\n  id: multica\napollo:\n  meta: " + meta.URL + "\n  bootstrap:\n    enabled: true\n    namespaces: application\nredis:\n  host: 172.30.11.78\n  port: 6379\n  db: 0\n"
	if err := os.WriteFile(filepath.Join(dir, "application-test-ali.yml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REDIS_URL", "redis://already-set:6379/0")
	if err := ApplyProfile("test-ali", dir); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("MULTICA_APP_URL"); got != "http://app.example" {
		t.Fatalf("MULTICA_APP_URL = %q", got)
	}
	if got := os.Getenv("CORS_ALLOWED_ORIGINS"); got != "http://app.example" {
		t.Fatalf("CORS_ALLOWED_ORIGINS = %q", got)
	}
	if got := os.Getenv("MULTICA_LARK_SECRET_KEY"); got != "a2V5" {
		t.Fatalf("MULTICA_LARK_SECRET_KEY = %q", got)
	}
	if got := os.Getenv("S3_BUCKET"); got != "uploads" {
		t.Fatalf("S3_BUCKET = %q", got)
	}
}

func TestApolloSignatureMatchesAccessKey(t *testing.T) {
	const timestamp = "1700000000000"
	const path = "/configs/multica/default/application"
	const secret = "top-secret"
	mac := hmac.New(sha1.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp + "\n" + path))
	want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if got := apolloSignature(timestamp, path, secret); got != want {
		t.Fatalf("signature = %q, want %q", got, want)
	}
}

func TestApplyProfileSignsApolloRequests(t *testing.T) {
	const secret = "top-secret"
	t.Setenv("APOLLO_ACCESSKEY_SECRET", secret)
	t.Setenv("APOLLO_ACCESS_KEY_SECRET", "")
	var seen []string
	configService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.EscapedPath()+" "+r.Header.Get("Authorization"))
		if !validApolloAuth(r, "multica", secret) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"configurations":{"redis.host":"10.2.2.2","redis.port":"6379","redis.db":"0"}}`))
	}))
	defer configService.Close()
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.EscapedPath()+" "+r.Header.Get("Authorization"))
		if !validApolloAuth(r, "multica", secret) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[{"homepageUrl":"` + configService.URL + `"}]`))
	}))
	defer meta.Close()

	dir := t.TempDir()
	body := "app:\n  id: multica\napollo:\n  meta: " + meta.URL + "\n  bootstrap:\n    enabled: true\n    namespaces: application\nredis:\n  host: 172.30.11.78\n  port: 6379\n  db: 0\n"
	if err := os.WriteFile(filepath.Join(dir, "application-test-ali.yml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REDIS_URL", "")
	if err := ApplyProfile("test-ali", dir); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("REDIS_URL"); got != "redis://10.2.2.2:6379/0" {
		t.Fatalf("REDIS_URL = %q, requests %v", got, seen)
	}
	if len(seen) != 2 || !strings.HasPrefix(seen[0], "/services/config Apollo multica:") || !strings.HasPrefix(seen[1], "/configs/multica/default/application Apollo multica:") {
		t.Fatalf("requests = %v", seen)
	}
}

func TestApplyProfileUsesFileAccessKey(t *testing.T) {
	t.Setenv("APOLLO_ACCESSKEY_SECRET", "")
	t.Setenv("APOLLO_ACCESS_KEY_SECRET", "")
	configService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !validApolloAuth(r, "multica", "file-secret") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"configurations":{"redis.host":"10.3.3.3","redis.port":"6379","redis.db":"0"}}`))
	}))
	defer configService.Close()
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !validApolloAuth(r, "multica", "file-secret") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[{"homepageUrl":"` + configService.URL + `"}]`))
	}))
	defer meta.Close()
	dir := t.TempDir()
	body := "app:\n  id: multica\napollo:\n  meta: " + meta.URL + "\n  accesskey:\n    secret: file-secret\n  bootstrap:\n    enabled: true\n    namespaces: application\nredis:\n  host: 172.30.11.78\n  port: 6379\n  db: 0\n"
	if err := os.WriteFile(filepath.Join(dir, "application-test-ali.yml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REDIS_URL", "")
	if err := ApplyProfile("test-ali", dir); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("REDIS_URL"); got != "redis://10.3.3.3:6379/0" {
		t.Fatalf("REDIS_URL = %q", got)
	}
}

func validApolloAuth(r *http.Request, appID, secret string) bool {
	timestamp := r.Header.Get("Timestamp")
	authorization := r.Header.Get("Authorization")
	if timestamp == "" || authorization == "" {
		return false
	}
	path := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	return authorization == "Apollo "+appID+":"+apolloSignature(timestamp, path, secret)
}

func TestEmptyProfileSkipsApollo(t *testing.T) {
	t.Setenv("REDIS_URL", "")
	if err := ApplyProfile("", ""); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("REDIS_URL") != "" {
		t.Fatalf("local profile set REDIS_URL = %q", os.Getenv("REDIS_URL"))
	}
}

func repoConfigDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "config")
}
