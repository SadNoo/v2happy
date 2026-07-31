package main

import (
	"encoding/json"
	"io/ioutil"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBuildConfigPreservesSpecialSecrets(t *testing.T) {
	values := map[string]string{
		"node_id":     "37, 38,37",
		"MYSQLHOST":   "127.0.0.1",
		"MYSQLUSR":    "v2lite_test",
		"MYSQLPASSWD": "line one\n\"quoted\"\\tail\tend",
		"MYSQLDBNAME": "sspanel_test",
		"PANEL_KEY":   "panel\nkey",
	}
	config, err := buildConfig(func(name string) string { return values[name] })
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(config.SSPanel.NodeIDs, []uint64{37, 38}) {
		t.Fatalf("node IDs=%v", config.SSPanel.NodeIDs)
	}
	if config.SSPanel.MySQL.Password != values["MYSQLPASSWD"] {
		t.Fatal("password changed during configuration generation")
	}

	path := filepath.Join(t.TempDir(), "config.json")
	if err := writeConfig(path, config); err != nil {
		t.Fatal(err)
	}
	data, err := ioutil.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded generatedConfig
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("invalid generated JSON: %v", err)
	}
	if decoded.SSPanel.MySQL.Password != values["MYSQLPASSWD"] {
		t.Fatal("password did not round trip through JSON")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode=%o, want 600", info.Mode().Perm())
	}
}

func TestRedactConfig(t *testing.T) {
	config := generatedConfig{SSPanel: panelConfig{
		PanelKey:  "panel-secret",
		CFKey:     "cf-secret",
		AliKey:    "ali-key",
		AliSecret: "ali-secret",
		MySQL:     mysqlConfig{Password: "mysql-secret"},
	}}
	redactConfig(&config)
	if config.SSPanel.PanelKey != "***" || config.SSPanel.MySQL.Password != "***" || config.SSPanel.CFKey != "***" || config.SSPanel.AliKey != "***" || config.SSPanel.AliSecret != "***" {
		t.Fatal("not all sensitive fields were redacted")
	}
}

func TestBuildConfigRejectsInvalidNodeID(t *testing.T) {
	_, err := buildConfig(func(name string) string {
		if name == "node_id" {
			return "37,invalid"
		}
		return ""
	})
	if err == nil {
		t.Fatal("invalid node ID was accepted")
	}
}

func TestBuildConfigRejectsInvalidNumericAndBooleanEnvironment(t *testing.T) {
	tests := []struct {
		name      string
		key       string
		value     string
		wantError string
	}{
		{name: "invalid number", key: "CHECK_RATE", value: "fast", wantError: "invalid CHECK_RATE"},
		{name: "uint32 overflow", key: "CHECK_RATE", value: "4294967296", wantError: "unsigned 32-bit"},
		{name: "invalid boolean", key: "FORCE_MEMORY_RELEASE", value: "sometimes", wantError: "invalid FORCE_MEMORY_RELEASE"},
		{name: "zero mysql port", key: "MYSQLPORT", value: "0", wantError: "MYSQLPORT"},
		{name: "oversized mysql port", key: "MYSQLPORT", value: "65536", wantError: "MYSQLPORT"},
		{name: "unsupported backend mode", key: "USEMYSQL", value: "0", wantError: "USEMYSQL must be 1"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			values := validEnvironment()
			values[test.key] = test.value
			_, err := buildConfig(func(name string) string { return values[name] })
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error=%v, want substring %q", err, test.wantError)
			}
		})
	}
}

func TestBuildConfigRequiresDatabaseEnvironment(t *testing.T) {
	tests := []struct {
		name      string
		key       string
		wantError string
	}{
		{name: "host", key: "MYSQLHOST", wantError: "MYSQLHOST is required"},
		{name: "user", key: "MYSQLUSR", wantError: "MYSQLUSR is required"},
		{name: "database", key: "MYSQLDBNAME", wantError: "MYSQLDBNAME is required"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			values := validEnvironment()
			delete(values, test.key)
			_, err := buildConfig(func(name string) string { return values[name] })
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error=%v, want substring %q", err, test.wantError)
			}
		})
	}
}

func TestBuildConfigAllowsEmptyDatabasePassword(t *testing.T) {
	values := validEnvironment()
	delete(values, "MYSQLPASSWD")
	config, err := buildConfig(func(name string) string { return values[name] })
	if err != nil {
		t.Fatal(err)
	}
	if config.SSPanel.MySQL.Password != "" {
		t.Fatalf("password=%q, want empty", config.SSPanel.MySQL.Password)
	}
}

func TestBuildConfigAllowsZeroCheckRateForLegacyDefault(t *testing.T) {
	values := validEnvironment()
	values["CHECK_RATE"] = "0"
	config, err := buildConfig(func(name string) string { return values[name] })
	if err != nil {
		t.Fatal(err)
	}
	if config.SSPanel.CheckRate != 0 {
		t.Fatalf("check rate=%d, want 0 for the runtime default", config.SSPanel.CheckRate)
	}
}

func TestBuildConfigAcceptsDocumentedBooleanValues(t *testing.T) {
	values := validEnvironment()
	values["PROXY_TCP"] = "no"
	values["FORCE_MEMORY_RELEASE"] = "on"
	config, err := buildConfig(func(name string) string { return values[name] })
	if err != nil {
		t.Fatal(err)
	}
	if config.SSPanel.ProxyTCP {
		t.Fatal("PROXY_TCP=no was not parsed as false")
	}
	if !config.SSPanel.ForceMemoryRelease {
		t.Fatal("FORCE_MEMORY_RELEASE=on was not parsed as true")
	}
}

func validEnvironment() map[string]string {
	return map[string]string{
		"node_id":     "37",
		"MYSQLHOST":   "127.0.0.1",
		"MYSQLUSR":    "v2lite_test",
		"MYSQLPASSWD": "test-password",
		"MYSQLDBNAME": "sspanel_test",
	}
}
