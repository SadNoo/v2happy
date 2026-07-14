package main

import (
	"encoding/json"
	"io/ioutil"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestBuildConfigPreservesSpecialSecrets(t *testing.T) {
	values := map[string]string{
		"node_id":     "37, 38,37",
		"MYSQLPASSWD": "line one\n\"quoted\"\\tail\tend",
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
