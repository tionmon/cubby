package main

import (
	"flag"
	"reflect"
	"testing"
)

func TestReorderFlagsFirst(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	var listen string
	var ro bool
	var auths stringSliceFlag
	fs.StringVar(&listen, "listen", "", "")
	fs.BoolVar(&ro, "read-only", false, "")
	fs.Var(&auths, "a", "")

	in := []string{"./photos", "-a", "admin:pass@/:rw", "--read-only", "--listen", ":9090", "-a", "@/public"}
	out := reorderFlagsFirst(fs, in)
	if err := fs.Parse(out); err != nil {
		t.Fatal(err)
	}
	if listen != ":9090" || !ro || !reflect.DeepEqual([]string(auths), []string{"admin:pass@/:rw", "@/public"}) {
		t.Fatalf("unexpected flags: listen=%q ro=%v auths=%v", listen, ro, auths)
	}
	if !reflect.DeepEqual(fs.Args(), []string{"./photos"}) {
		t.Fatalf("unexpected positional args: %v", fs.Args())
	}
}

func TestReorderFlagsFirstUserAdd(t *testing.T) {
	fs := flag.NewFlagSet("user add", flag.ContinueOnError)
	var dataDir, role string
	fs.StringVar(&dataDir, "data-dir", "./data", "")
	fs.StringVar(&role, "role", "user", "")

	in := []string{"alice", "pass123", "--role", "admin", "--data-dir", "/tmp/cubby-test"}
	if err := fs.Parse(reorderFlagsFirst(fs, in)); err != nil {
		t.Fatal(err)
	}
	if role != "admin" || dataDir != "/tmp/cubby-test" {
		t.Fatalf("unexpected parsed flags: role=%q dataDir=%q", role, dataDir)
	}
	if !reflect.DeepEqual(fs.Args(), []string{"alice", "pass123"}) {
		t.Fatalf("unexpected positional args: %v", fs.Args())
	}
}
