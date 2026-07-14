#!/bin/sh
set -eu

config_path="${CONFIG_PATH:-/etc/v2happy/config.json}"
/usr/local/bin/v2happy-config -output "$config_path"

if [ "${PRINT_CONFIG:-0}" = "1" ]; then
  /usr/local/bin/v2happy-config -output "$config_path" -print-redacted
fi

exec /usr/local/bin/v2happy -config="$config_path" "$@"
