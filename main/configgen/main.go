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

type configEnvParser struct {
	getenv envLookup
	err    error
}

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
	parser := configEnvParser{getenv: getenv}
	config := generatedConfig{
		Log: logConfig{
			Access:   valueOrDefault(firstEnv(getenv, "ACCESS_LOG"), "none"),
			Error:    firstEnv(getenv, "ERROR_LOG"),
			LogLevel: valueOrDefault(firstEnv(getenv, "LOGLEVEL", "loglevel"), "info"),
		},
		SSPanel: panelConfig{
			NodeID:             nodeIDs[0],
			NodeIDs:            nodeIDs,
			CheckRate:          parser.number(60, "CHECK_RATE", "checkRate"),
			SpeedTestCheckRate: parser.number(0, "SpeedTestCheckRate", "SPEEDTEST_CHECK_RATE", "speedtest"),
			PanelURL:           firstEnv(getenv, "PANEL_URL", "panelUrl"),
			PanelKey:           firstEnv(getenv, "PANEL_KEY", "panelKey"),
			DownWithPanel:      parser.number(0, "downWithPanel", "DOWN_WITH_PANEL"),
			MuRegex:            firstEnv(getenv, "MU_REGEX", "mu_regex"),
			MuSuffix:           firstEnv(getenv, "MU_SUFFIX", "mu_suffix"),
			MySQL: mysqlConfig{
				Host:     firstEnv(getenv, "MYSQLHOST"),
				Port:     parser.number(3306, "MYSQLPORT"),
				User:     firstEnv(getenv, "MYSQLUSR"),
				Password: firstEnv(getenv, "MYSQLPASSWD"),
				DBName:   firstEnv(getenv, "MYSQLDBNAME"),
			},
			PanelType:           valueOrDefault(firstEnv(getenv, "PANELTYPE"), "0"),
			UseMySQL:            parser.number(1, "usemysql", "USEMYSQL"),
			CFKey:               firstEnv(getenv, "CF_KEY", "cf_key"),
			CFEmail:             firstEnv(getenv, "CF_EMAIL", "cf_email"),
			ProxyTCP:            parser.boolean("PROXY_TCP", "proxy_tcp"),
			AliKey:              firstEnv(getenv, "ALI_KEY", "ali_key"),
			AliSecret:           firstEnv(getenv, "ALI_SECRET", "ali_secret"),
			CacheDurationSec:    parser.number(0, "CACHE_DURATION_SEC", "cache_duration_sec"),
			HTMLPath:            firstEnv(getenv, "HTML_PATH", "html_path"),
			TrafficReportSec:    parser.number(60, "TRAFFIC_REPORT_SEC", "trafficReportSec"),
			AliveIPReportSec:    parser.number(60, "ALIVE_IP_REPORT_SEC", "aliveIpReportSec"),
			NodeReportSec:       parser.number(60, "NODE_REPORT_SEC", "nodeReportSec"),
			OnlineReportSec:     parser.number(60, "ONLINE_REPORT_SEC", "onlineReportSec"),
			MemoryReportSec:     parser.number(60, "MEMORY_REPORT_SEC", "memoryReportSec"),
			DetectRuleMaxCount:  parser.number(1000, "DETECT_RULE_MAX_COUNT", "detectRuleMaxCount"),
			DetectRuleMaxLength: parser.number(2048, "DETECT_RULE_MAX_LENGTH", "detectRuleMaxLength"),
			ForceMemoryRelease:  parser.boolean("FORCE_MEMORY_RELEASE", "forceMemoryRelease"),
		},
		Outbounds: []outboundConfig{{Protocol: "freedom", Tag: "direct"}},
	}
	if parser.err != nil {
		return generatedConfig{}, parser.err
	}
	if err := validateGeneratedConfig(config); err != nil {
		return generatedConfig{}, err
	}
	return config, nil
}

func firstEnv(getenv envLookup, names ...string) string {
	value, _ := firstEnvWithName(getenv, names...)
	return value
}

func firstEnvWithName(getenv envLookup, names ...string) (string, string) {
	for _, name := range names {
		if value := getenv(name); value != "" {
			return value, name
		}
	}
	return "", ""
}

func valueOrDefault(value string, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func (p *configEnvParser) number(fallback uint64, names ...string) uint64 {
	value, err := numberEnv(p.getenv, fallback, names...)
	if err != nil && p.err == nil {
		p.err = err
	}
	return value
}

func (p *configEnvParser) boolean(names ...string) bool {
	value, err := boolEnv(p.getenv, names...)
	if err != nil && p.err == nil {
		p.err = err
	}
	return value
}

func numberEnv(getenv envLookup, fallback uint64, names ...string) (uint64, error) {
	value, name := firstEnvWithName(getenv, names...)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
	if err != nil || parsed > uint64(1<<32-1) {
		return fallback, fmt.Errorf("invalid %s value %q: expected an unsigned 32-bit integer", name, value)
	}
	return parsed, nil
}

func boolEnv(getenv envLookup, names ...string) (bool, error) {
	value, name := firstEnvWithName(getenv, names...)
	if value == "" {
		return false, nil
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	}
	return false, fmt.Errorf("invalid %s value %q: expected true/false, 1/0, yes/no, or on/off", name, value)
}

func validateGeneratedConfig(config generatedConfig) error {
	if strings.TrimSpace(config.SSPanel.MySQL.Host) == "" {
		return errors.New("MYSQLHOST is required")
	}
	if config.SSPanel.MySQL.Port == 0 || config.SSPanel.MySQL.Port > 65535 {
		return fmt.Errorf("invalid MYSQLPORT %d: expected a value between 1 and 65535", config.SSPanel.MySQL.Port)
	}
	if strings.TrimSpace(config.SSPanel.MySQL.User) == "" {
		return errors.New("MYSQLUSR is required")
	}
	if strings.TrimSpace(config.SSPanel.MySQL.DBName) == "" {
		return errors.New("MYSQLDBNAME is required")
	}
	if config.SSPanel.UseMySQL != 1 {
		return errors.New("USEMYSQL must be 1; v2lite only supports direct MySQL mode")
	}
	return nil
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
