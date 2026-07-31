package all

import (
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

func TestLiteDistroUsesExpectedExplicitImports(t *testing.T) {
	allowed := map[string]struct{}{
		"v2ray.com/core/app/dispatcher":           {},
		"v2ray.com/core/app/dns":                  {},
		"v2ray.com/core/app/log":                  {},
		"v2ray.com/core/app/policy":               {},
		"v2ray.com/core/app/proxyman/inbound":     {},
		"v2ray.com/core/app/proxyman/outbound":    {},
		"v2ray.com/core/app/router":               {},
		"v2ray.com/core/app/sspanel":              {},
		"v2ray.com/core/app/stats":                {},
		"v2ray.com/core/main/confloader/external": {},
		"v2ray.com/core/main/jsonlite":            {},
		"v2ray.com/core/proxy/blackhole":          {},
		"v2ray.com/core/proxy/freedom":            {},
		"v2ray.com/core/proxy/vmess/inbound":      {},
		"v2ray.com/core/transport/internet/tcp":   {},
	}

	file, err := parser.ParseFile(token.NewFileSet(), "all.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]struct{}, len(file.Imports))
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := allowed[path]; !ok {
			t.Fatalf("unexpected runtime registration import %q", path)
		}
		seen[path] = struct{}{}
	}
	for path := range allowed {
		if _, ok := seen[path]; !ok {
			t.Errorf("required runtime registration import %q is missing", path)
		}
	}
}
