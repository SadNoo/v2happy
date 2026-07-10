#!/bin/sh
set -eu

json_escape() {
  printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'
}

number_or_default() {
  value="$1"
  default="$2"
  case "$value" in
    ''|*[!0-9]*) printf '%s' "$default" ;;
    *) printf '%s' "$value" ;;
  esac
}

first_node_id() {
  raw="$1"
  first="${raw%%,*}"
  first="$(printf '%s' "$first" | tr -d '[:space:]')"
  number_or_default "$first" "0"
}

node_ids_json() {
  raw="$1"
  result=""
  old_ifs="$IFS"
  IFS=','
  for item in $raw; do
    item="$(printf '%s' "$item" | tr -d '[:space:]')"
    case "$item" in
      ''|*[!0-9]*) continue ;;
    esac
    if [ -z "$result" ]; then
      result="$item"
    else
      result="$result,$item"
    fi
  done
  IFS="$old_ifs"
  if [ -z "$result" ]; then
    result="$(first_node_id "$raw")"
  fi
  printf '[%s]' "$result"
}

bool_or_false() {
  value="$1"
  case "$value" in
    1|true|TRUE|yes|YES|on|ON) printf 'true' ;;
    *) printf 'false' ;;
  esac
}

node_id_raw="${node_id:-${NODE_ID:-}}"
if [ -z "$node_id_raw" ]; then
  echo "SSPanel ERROR: node_id is required" >&2
  exit 1
fi

config_path="${CONFIG_PATH:-/etc/v2happy/config.json}"
mkdir -p "$(dirname "$config_path")"

nodeid="$(first_node_id "$node_id_raw")"
nodeids="$(node_ids_json "$node_id_raw")"

check_rate="$(number_or_default "${CHECK_RATE:-${checkRate:-60}}" "60")"
speedtest_rate="$(number_or_default "${SpeedTestCheckRate:-${SPEEDTEST_CHECK_RATE:-${speedtest:-0}}}" "0")"
down_with_panel="$(number_or_default "${downWithPanel:-${DOWN_WITH_PANEL:-0}}" "0")"
use_mysql="$(number_or_default "${usemysql:-${USEMYSQL:-1}}" "1")"
mysql_port="$(number_or_default "${MYSQLPORT:-3306}" "3306")"
traffic_report_sec="$(number_or_default "${TRAFFIC_REPORT_SEC:-${trafficReportSec:-60}}" "60")"
alive_ip_report_sec="$(number_or_default "${ALIVE_IP_REPORT_SEC:-${aliveIpReportSec:-60}}" "60")"
node_report_sec="$(number_or_default "${NODE_REPORT_SEC:-${nodeReportSec:-60}}" "60")"
online_report_sec="$(number_or_default "${ONLINE_REPORT_SEC:-${onlineReportSec:-60}}" "60")"
memory_report_sec="$(number_or_default "${MEMORY_REPORT_SEC:-${memoryReportSec:-60}}" "60")"
cache_duration_sec="$(number_or_default "${CACHE_DURATION_SEC:-${cache_duration_sec:-0}}" "0")"
detect_rule_max_count="$(number_or_default "${DETECT_RULE_MAX_COUNT:-${detectRuleMaxCount:-1000}}" "1000")"
detect_rule_max_length="$(number_or_default "${DETECT_RULE_MAX_LENGTH:-${detectRuleMaxLength:-2048}}" "2048")"
force_memory_release="$(bool_or_false "${FORCE_MEMORY_RELEASE:-${forceMemoryRelease:-0}}")"

loglevel="${LOGLEVEL:-${loglevel:-info}}"
access_log="${ACCESS_LOG:-none}"
error_log="${ERROR_LOG:-}"

cat > "$config_path" <<EOF
{
  "log": {
    "access": "$(json_escape "$access_log")",
    "error": "$(json_escape "$error_log")",
    "loglevel": "$(json_escape "$loglevel")"
  },
  "sspanel": {
    "nodeid": $nodeid,
    "nodeids": $nodeids,
    "checkRate": $check_rate,
    "SpeedTestCheckRate": $speedtest_rate,
    "panelUrl": "$(json_escape "${PANEL_URL:-${panelUrl:-}}")",
    "panelKey": "$(json_escape "${PANEL_KEY:-${panelKey:-}}")",
    "downWithPanel": $down_with_panel,
    "mu_regex": "$(json_escape "${MU_REGEX:-${mu_regex:-}}")",
    "mu_suffix": "$(json_escape "${MU_SUFFIX:-${mu_suffix:-}}")",
    "mysql": {
      "host": "$(json_escape "${MYSQLHOST:-}")",
      "port": $mysql_port,
      "user": "$(json_escape "${MYSQLUSR:-}")",
      "password": "$(json_escape "${MYSQLPASSWD:-}")",
      "dbname": "$(json_escape "${MYSQLDBNAME:-}")"
    },
    "paneltype": "$(json_escape "${PANELTYPE:-0}")",
    "usemysql": $use_mysql,
    "cf_key": "$(json_escape "${CF_KEY:-${cf_key:-}}")",
    "cf_email": "$(json_escape "${CF_EMAIL:-${cf_email:-}}")",
    "proxy_tcp": $(bool_or_false "${PROXY_TCP:-${proxy_tcp:-0}}"),
    "ali_key": "$(json_escape "${ALI_KEY:-${ali_key:-}}")",
    "ali_secret": "$(json_escape "${ALI_SECRET:-${ali_secret:-}}")",
    "cache_duration_sec": $cache_duration_sec,
    "html_path": "$(json_escape "${HTML_PATH:-${html_path:-}}")",
    "trafficReportSec": $traffic_report_sec,
    "aliveIpReportSec": $alive_ip_report_sec,
    "nodeReportSec": $node_report_sec,
    "onlineReportSec": $online_report_sec,
    "memoryReportSec": $memory_report_sec,
    "detectRuleMaxCount": $detect_rule_max_count,
    "detectRuleMaxLength": $detect_rule_max_length,
    "forceMemoryRelease": $force_memory_release
  },
  "outbounds": [
    {
      "protocol": "freedom",
      "tag": "direct"
    }
  ]
}
EOF

if [ "${PRINT_CONFIG:-0}" = "1" ]; then
  sed \
    -e 's/"password": "[^"]*"/"password": "***"/g' \
    -e 's/"panelKey": "[^"]*"/"panelKey": "***"/g' \
    -e 's/"cf_key": "[^"]*"/"cf_key": "***"/g' \
    -e 's/"ali_key": "[^"]*"/"ali_key": "***"/g' \
    -e 's/"ali_secret": "[^"]*"/"ali_secret": "***"/g' \
    "$config_path"
fi

exec /usr/local/bin/v2happy -config="$config_path" "$@"
