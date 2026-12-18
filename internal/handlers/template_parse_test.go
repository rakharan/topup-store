package handlers

import (
	"os"
	"testing"
)

func TestTemplatesParseJB(t *testing.T) {
	if _, err := os.Stat("web/templates"); err != nil {
		if err := os.Chdir("../.."); err != nil {
			t.Fatalf("chdir: %v", err)
		}
	}
	tmpl, err := parseTemplates()
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for _, n := range []string{"jb.html", "jb-detail.html", "admin.html", "status.html"} {
		if tmpl.Lookup(n) == nil {
			t.Errorf("missing %s", n)
		}
	}
}
