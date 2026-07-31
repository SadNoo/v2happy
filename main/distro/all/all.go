package all

import (
	// The following are necessary as they register handlers in their init functions.

	// Required features. Can't remove unless there is replacements.
	_ "v2ray.com/core/app/dispatcher"
	_ "v2ray.com/core/app/proxyman/inbound"
	_ "v2ray.com/core/app/proxyman/outbound"

	// SSPanel VMess single-port runtime features.
	_ "v2ray.com/core/app/dns"
	_ "v2ray.com/core/app/log"
	_ "v2ray.com/core/app/policy"
	_ "v2ray.com/core/app/router"
	_ "v2ray.com/core/app/sspanel"
	_ "v2ray.com/core/app/stats"

	// Proxies used by this backend.
	_ "v2ray.com/core/proxy/blackhole"
	_ "v2ray.com/core/proxy/freedom"
	_ "v2ray.com/core/proxy/vmess/inbound"

	// TCP is the only registered listener transport. VMess UDP targets are
	// carried inside the TCP connection; no native UDP listener is registered.
	_ "v2ray.com/core/transport/internet/tcp"

	// JSON config support. Choose only one from the two below.
	// The following line loads JSON from v2ctl
	// _ "v2ray.com/core/main/json"
	// The following line loads the SSPanel-only lite JSON format.
	_ "v2ray.com/core/main/jsonlite"

	// Load config from file or http(s)
	_ "v2ray.com/core/main/confloader/external"
)
