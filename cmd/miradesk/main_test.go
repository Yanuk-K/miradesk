package main

import "testing"

func TestParsePostArgs(t *testing.T) {
	path, name, demo, start, err := parsePostArgs([]string{
		"post", "strategies/uk-cpi/strategy.json", "--name", "uk-cpi", "--demo", "--idempotency-key", "abc-123", "--json",
	})
	if err != nil || path != "strategies/uk-cpi/strategy.json" || name != "uk-cpi" || !demo || !start {
		t.Fatalf("parse = path %q name %q demo %v start %v err %v", path, name, demo, start, err)
	}
	path, name, demo, start, err = parsePostArgs([]string{"post", "--no-start", "--name=plain", "f.json"})
	if err != nil || path != "f.json" || name != "plain" || demo || start {
		t.Fatalf("parse = path %q name %q demo %v start %v err %v", path, name, demo, start, err)
	}
	if _, _, _, _, err := parsePostArgs([]string{"post", "--name", "x"}); err == nil {
		t.Fatal("missing strategy file must error")
	}
}
