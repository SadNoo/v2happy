#!/bin/sh
set -eu

configure_nofile() {
  requested="${NOFILE_MIN:-131072}"
  case "$requested" in
    ''|*[!0-9]*)
      echo "SSPanel ERROR: NOFILE_MIN must be a non-negative integer" >&2
      exit 1
      ;;
  esac

  soft="$(ulimit -S -n)"
  hard="$(ulimit -H -n)"
  if [ "$requested" -eq 0 ]; then
    echo "SSPanel INFO: nofile adjustment disabled soft=$soft hard=$hard"
    return
  fi

  target="$requested"
  if [ "$hard" != "unlimited" ] && [ "$target" -gt "$hard" ]; then
    target="$hard"
    echo "SSPanel WARNING: requested NOFILE_MIN=$requested exceeds hard limit=$hard; using $target" >&2
  fi
  if [ "$soft" != "unlimited" ] && [ "$soft" -lt "$target" ]; then
    if ! ulimit -S -n "$target"; then
      echo "SSPanel ERROR: failed to raise nofile soft limit from $soft to $target" >&2
      exit 1
    fi
    soft="$(ulimit -S -n)"
  fi
  echo "SSPanel INFO: nofile configured soft=$soft hard=$hard requested_min=$requested"
}

configure_nofile

config_path="${CONFIG_PATH:-/etc/v2happy/config.json}"
/usr/local/bin/v2happy-config -output "$config_path"

if [ "${PRINT_CONFIG:-0}" = "1" ]; then
  /usr/local/bin/v2happy-config -output "$config_path" -print-redacted
fi

exec /usr/local/bin/v2happy -config="$config_path" "$@"
