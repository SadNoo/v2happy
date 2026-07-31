package main

import (
	"strings"
	"testing"

	"v2ray.com/core/common/cmdarg"
)

func TestValidateConfigFileCount(t *testing.T) {
	if err := validateConfigFileCount(nil); err != nil {
		t.Fatal(err)
	}
	if err := validateConfigFileCount(cmdarg.Arg{"config.json"}); err != nil {
		t.Fatal(err)
	}
	if err := validateConfigFileCount(cmdarg.Arg{"first.json", "second.json"}); err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("error=%v, want an explicit single-config error", err)
	}
}
