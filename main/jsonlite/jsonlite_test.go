package jsonlite

import (
	"strings"
	"testing"

	"v2ray.com/core/common/cmdarg"
)

const validLiteJSON = `{
  "log": {"loglevel": "info"},
  "sspanel": {
    "nodeid": 37,
    "nodeids": [37, 38],
    "usemysql": 1,
    "mysql": {
      "host": "127.0.0.1",
      "port": 3306,
      "user": "v2lite_test",
      "password": "test-password",
      "dbname": "sspanel_test"
    }
  },
  "outbounds": [{"protocol": "freedom", "tag": "direct"}]
}`

func TestLoadConfigAcceptsSupportedLiteConfig(t *testing.T) {
	if _, err := loadConfig(strings.NewReader(validLiteJSON)); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigRejectsMultipleConfigFiles(t *testing.T) {
	_, err := loadConfig(cmdarg.Arg{"first.json", "second.json"})
	if err == nil || !strings.Contains(err.Error(), "exactly one config file") {
		t.Fatalf("error=%v, want an explicit single-config error", err)
	}
}

func TestLoadConfigRejectsUnknownFieldsAndTrailingContent(t *testing.T) {
	tests := []struct {
		name      string
		config    string
		wantError string
	}{
		{
			name:      "unknown top-level field",
			config:    strings.Replace(validLiteJSON, `"log":`, `"unexpected": true, "log":`, 1),
			wantError: "unknown field",
		},
		{
			name:      "unknown nested field",
			config:    strings.Replace(validLiteJSON, `"dbname": "sspanel_test"`, `"dbname": "sspanel_test", "unexpected": true`, 1),
			wantError: "unknown field",
		},
		{
			name:      "second JSON value",
			config:    validLiteJSON + ` {}`,
			wantError: "multiple JSON values",
		},
		{
			name:      "non-JSON trailing content",
			config:    validLiteJSON + ` trailing`,
			wantError: "trailing content",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadConfig(strings.NewReader(test.config))
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error=%v, want substring %q", err, test.wantError)
			}
		})
	}
}

func TestLoadConfigValidatesRequiredSSPanelFields(t *testing.T) {
	tests := []struct {
		name      string
		config    string
		wantError string
	}{
		{
			name:      "missing sspanel",
			config:    `{}`,
			wantError: "requires sspanel",
		},
		{
			name:      "missing node",
			config:    `{"sspanel":{"usemysql":1,"mysql":{"host":"db","user":"user","password":"password","dbname":"panel"}}}`,
			wantError: "nodeid",
		},
		{
			name:      "non-MySQL mode",
			config:    `{"sspanel":{"nodeid":1,"usemysql":0,"mysql":{"host":"db","user":"user","password":"password","dbname":"panel"}}}`,
			wantError: "usemysql",
		},
		{
			name:      "missing mysql",
			config:    `{"sspanel":{"nodeid":1,"usemysql":1}}`,
			wantError: "sspanel.mysql",
		},
		{
			name:      "missing mysql host",
			config:    `{"sspanel":{"nodeid":1,"usemysql":1,"mysql":{"user":"user","password":"password","dbname":"panel"}}}`,
			wantError: "mysql.host",
		},
		{
			name:      "zero mysql port",
			config:    `{"sspanel":{"nodeid":1,"usemysql":1,"mysql":{"host":"db","port":0,"user":"user","password":"password","dbname":"panel"}}}`,
			wantError: "mysql.port",
		},
		{
			name:      "invalid mysql port",
			config:    `{"sspanel":{"nodeid":1,"usemysql":1,"mysql":{"host":"db","port":65536,"user":"user","password":"password","dbname":"panel"}}}`,
			wantError: "mysql.port",
		},
		{
			name:      "missing mysql user",
			config:    `{"sspanel":{"nodeid":1,"usemysql":1,"mysql":{"host":"db","password":"password","dbname":"panel"}}}`,
			wantError: "mysql.user",
		},
		{
			name:      "missing mysql database",
			config:    `{"sspanel":{"nodeid":1,"usemysql":1,"mysql":{"host":"db","user":"user","password":"password"}}}`,
			wantError: "mysql.dbname",
		},
		{
			name:      "duplicate node IDs",
			config:    `{"sspanel":{"nodeids":[1,1],"usemysql":1,"mysql":{"host":"db","user":"user","password":"password","dbname":"panel"}}}`,
			wantError: "duplicate",
		},
		{
			name:      "conflicting node fields",
			config:    `{"sspanel":{"nodeid":1,"nodeids":[2],"usemysql":1,"mysql":{"host":"db","user":"user","password":"password","dbname":"panel"}}}`,
			wantError: "must match",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadConfig(strings.NewReader(test.config))
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error=%v, want substring %q", err, test.wantError)
			}
		})
	}
}

func TestSSPanelBuildDefaultsMySQLPort(t *testing.T) {
	config := (&liteSSPanelConfig{MySQL: &liteSSPanelMySQLConfig{}}).build()
	if config.MySQL == nil || config.MySQL.Port != 3306 {
		t.Fatalf("mysql port=%v, want 3306", config.MySQL)
	}
}

func TestSSPanelBuildDefaultsCheckRate(t *testing.T) {
	config := (&liteSSPanelConfig{CheckRate: 0}).build()
	if got := config.GetCheckRate(); got != 60 {
		t.Fatalf("effective check rate=%d, want 60", got)
	}
}

func TestLoadConfigAllowsZeroCheckRateForLegacyDefault(t *testing.T) {
	config := strings.Replace(validLiteJSON, `"usemysql": 1`, `"checkRate": 0, "usemysql": 1`, 1)
	if _, err := loadConfig(strings.NewReader(config)); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigAllowsEmptyMySQLPassword(t *testing.T) {
	config := strings.Replace(validLiteJSON, `"password": "test-password"`, `"password": ""`, 1)
	if _, err := loadConfig(strings.NewReader(config)); err != nil {
		t.Fatal(err)
	}
}
