package main

import (
	"flag"
	"io"
	"testing"
	"time"
)

func TestApplyEnv(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	addr := fs.String("addr", "127.0.0.1:8740", "")
	origins := fs.String("allow-origin", "", "")
	qa := fs.Bool("qa", false, "")
	every := fs.Duration("update-interval", 6*time.Hour, "")
	if err := fs.Parse([]string{"--addr", "0.0.0.0:1"}); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"HERMELIEN_ADDR":            "ignored:2", // the flag wins
		"HERMELIEN_ALLOW_ORIGIN":    "localhost:5173",
		"HERMELIEN_QA":              "true",
		"HERMELIEN_UPDATE_INTERVAL": "0",
	}
	err := applyEnv(fs, func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if *addr != "0.0.0.0:1" || *origins != "localhost:5173" || !*qa || *every != 0 {
		t.Fatalf("addr=%q origins=%q qa=%v every=%v", *addr, *origins, *qa, *every)
	}

	env = map[string]string{"HERMELIEN_QA": "maybe"}
	fs2 := flag.NewFlagSet("t", flag.ContinueOnError)
	fs2.Bool("qa", false, "")
	_ = fs2.Parse(nil)
	if err := applyEnv(fs2, func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err == nil {
		t.Fatal("bad value accepted")
	}
}
