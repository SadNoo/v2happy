package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/ioutil"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type logConfig struct {
	Access   string `json:"access"`
	Error    string `json:"error"`
	LogLevel string `json:"loglevel"`
}

type mysqlConfig struct {
	Host     string `json:"host"`
	Port     uint64 `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	DBName   string `json:"dbname"`
}

type panelConfig struct {
	NodeID              uint64      `json:"nodeid"`
	NodeIDs             []uint64    `json:"nodeids"`
	CheckRate           uint64      `json:"checkRate"`
	SpeedTestCheckRate  uint64      `json:"SpeedTestCheckRate"`
	PanelURL            string      `json:"panelUrl"`
	PanelKey            string      `json:"panelKey"`
	DownWithPanel       uint64      `json:"downWithPanel"`
	MuRegex             string      `json:"mu_regex"`
	MuSuffix            string      `json:"mu_suffix"`
	MySQL               mysqlConfig `json:"mysql"`
	PanelType           string      `json:"paneltype"`
	UseMySQL            uint64      `json:"usemysql"`
	CFKey               string      `json:"cf_key"`
	CFEmail             string      `json:"cf_email"`
	ProxyTCP            bool        `json:"proxy_tcp"`
	AliKey              string      `json:"ali_key"`
	AliSecret           string      `json:"ali_secret"`
	CacheDurationSec    uint64      `json:"cache_duration_sec"`
	HTMLPath            string      `json:"html_path"`
	TrafficReportSec    uint64      `json:"trafficReportSec"`
	AliveIPReportSec    uint64      `json:"aliveIpReportSec"`
	NodeReportSec       uint64      `json:"nodeReportSec"`
	OnlineReportSec     uint64      `json:"onlineReportSec"`
	MemoryReportSec     uint64      `json:"memoryReportSec"`
	DetectRuleMaxCount  uint64      `json:"detectRuleMaxCount"`
	DetectRuleMaxLength uint64      `json:"detectRuleMaxLength"`
	ForceMemoryRelease  bool        `json:"forceMemoryRelease"`
}

type outboundConfig struct {
	Protocol string `json:"protocol"`
	Tag      string `json:"tag"`
}

type generatedConfig struct {
	Log       logConfig        `json:"log"`
	SSPanel   panelConfig      `json:"sspanel"`
	Outbounds []outboundConfig `json:"outbounds"`
}

type envLookup func(string) string

func main() {
	output := flag.String("output", "/etc/v2happy/config.json", "configuration output path")
	printRedacted := flag.Bool("print-redacted", false, "print a redacted configuration")
	flag.Parse()

	config, err := buildConfig(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "SSPanel ERROR:", err)
		os.Exit(1)
	}
	if err := writeConfig(*output, config); err != nil {
		fmt.Fprintln(os.Stderr, "SSPanel ERROR: write config:", err)
		os.Exit(1)
	}
	if *printRedacted {
		redactConfig(&config)
		if err := writeJSON(os.Stdout, config); err != nil {
			fmt.Fprintln(os.Stderr, "SSPanel ERROR: print config:", err)
			os.Exit(1)
		}
	}
}

func buildConfig(getenv envLookup) (generatedConfig, error) {
	nodeIDs, err := parseNodeIDs(firstEnv(getenv, "node_id", "NODE_ID"))
	if err != nil {
		return generatedConfig{}, err
	}
	return generatedConfig{
		Log: logConfig{
			Access:   valueOrDefault(firstEnv(getenv, "ACCESS_LOG"), "none"),
			Error:    firstEnv(getenv, "ERROR_LOG"),
			LogLevel: valueOrDefault(firstEnv(getenv, "LOGLEVEL", "loglevel"), "info"),
		},
		SSPanel: panelConfig{
			NodeID:             nodeIDs[0],
			NodeIDs:            nodeIDs,
			CheckRate:          numberEnv(getenv, 60, "CHECK_RATE", "checkRate"),
			SpeedTestCheckRate: numberEnv(getenv, 0, "SpeedTestCheckRate", "SPEEDTEST_CHECK_RATE", "speedtest"),
			PanelURL:           firstEnv(getenv, "PANEL_URL", "panelUrl"),
			PanelKey:           firstEnv(getenv, "PANEL_KEY", "panelKey"),
			DownWithPanel:      numberEnv(getenv, 0, "downWithPanel", "DOWN_WITH_PANEL"),
			MuRegex:            firstEnv(getenv, "MU_REGEX", "mu_regex"),
			MuSuffix:           firstEnv(getenv, "MU_SUFFIX", "mu_suffix"),
			MySQL: mysqlConfig{
				Host:     firstEnv(getenv, "MYSQLHOST"),
				Port:     numberEnv(getenv, 3306, "MYSQLPORT"),
				User:     firstEnv(getenv, "MYSQLUSR"),
				Password: firstEnv(getenv, "MYSQLPASSWD"),
				DBName:   firstEnv(getenv, "MYSQLDBNAME"),
			},
			PanelType:           valueOrDefault(firstEnv(getenv, "PANELTYPE"), "0"),
			UseMySQL:            numberEnv(getenv, 1, "usemysql", "USEMYSQL"),
			CFKey:               firstEnv(getenv, "CF_KEY", "cf_key"),
			CFEmail:             firstEnv(getenv, "CF_EMAIL", "cf_email"),
			ProxyTCP:            boolEnv(getenv, "PROXY_TCP", "proxy_tcp"),
			AliKey:              firstEnv(getenv, "ALI_KEY", "ali_key"),
			AliSecret:           firstEnv(getenv, "ALI_SECRET", "ali_secret"),
			CacheDurationSec:    numberEnv(getenv, 0, "CACHE_DURATION_SEC", "cache_duration_sec"),
			HTMLPath:            firstEnv(getenv, "HTML_PATH", "html_path"),
			TrafficReportSec:    numberEnv(getenv, 60, "TRAFFIC_REPORT_SEC", "trafficReportSec"),
			AliveIPReportSec:    numberEnv(getenv, 60, "ALIVE_IP_REPORT_SEC", "aliveIpReportSec"),
			NodeReportSec:       numberEnv(getenv, 60, "NODE_REPORT_SEC", "nodeReportSec"),
			OnlineReportSec:     numberEnv(getenv, 60, "ONLINE_REPORT_SEC", "onlineReportSec"),
			MemoryReportSec:     numberEnv(getenv, 60, "MEMORY_REPORT_SEC", "memoryReportSec"),
			DetectRuleMaxCount:  numberEnv(getenv, 1000, "DETECT_RULE_MAX_COUNT", "detectRuleMaxCount"),
			DetectRuleMaxLength: numberEnv(getenv, 2048, "DETECT_RULE_MAX_LENGTH", "detectRuleMaxLength"),
			ForceMemoryRelease:  boolEnv(getenv, "FORCE_MEMORY_RELEASE", "forceMemoryRelease"),
		},
		Outbounds: []outboundConfig{{Protocol: "freedom", Tag: "direct"}},
	}, nil
}

func firstEnv(getenv envLookup, names ...string) string {
	for _, name := range names {
		if value := getenv(name); value != "" {
			return value
		}
	}
	return ""
}

func valueOrDefault(value string, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func numberEnv(getenv envLookup, fallback uint64, names ...string) uint64 {
	value := firstEnv(getenv, names...)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return fallback
	}
	return parsed
}

func boolEnv(getenv envLookup, names ...string) bool {
	switch strings.ToLower(firstEnv(getenv, names...)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func parseNodeIDs(raw string) ([]uint64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("node_id is required")
	}
	result := make([]uint64, 0, 4)
	seen := make(map[uint64]struct{})
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		id, err := strconv.ParseUint(item, 10, 32)
		if err != nil || id == 0 {
			return nil, fmt.Errorf("invalid node_id %q", item)
		}
		if _, found := seen[id]; found {
			continue
		}
		seen[id] = struct{}{}
		result = append(result, id)
	}
	if len(result) == 0 {
		return nil, errors.New("node_id is required")
	}
	return result, nil
}

func writeConfig(path string, config generatedConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temporary, err := ioutil.TempFile(filepath.Dir(path), ".v2happy-config-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0600); err != nil {
		temporary.Close()
		return err
	}
	if err := writeJSON(temporary, config); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return os.Chmod(path, 0600)
}

func writeJSON(writer io.Writer, config generatedConfig) error {
	encoder := json.NewEncoder(writer)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(config)
}

func redactConfig(config *generatedConfig) {
	config.SSPanel.MySQL.Password = "***"
	config.SSPanel.PanelKey = "***"
	config.SSPanel.CFKey = "***"
	config.SSPanel.AliKey = "***"
	config.SSPanel.AliSecret = "***"
}
