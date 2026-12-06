package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunRejectsBadUsageBeforeConnecting(t *testing.T) {
	t.Setenv("AGENTFLOW_MYSQL_DSN", "")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "usage:"},
		{[]string{"drop"}, `unknown command "drop"`},
		{[]string{"mark"}, "usage:"},
		{[]string{"status", "extra"}, "usage:"},
		{[]string{"up", "-force"}, "flag provided but not defined"},
		{[]string{"status"}, "set -mysql-dsn or AGENTFLOW_MYSQL_DSN"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(tc.args, &stdout, &stderr); code != exitUsage {
			t.Errorf("%q: exit %d, want %d", tc.args, code, exitUsage)
		}
		if !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%q: stderr %q lacks %q", tc.args, stderr.String(), tc.want)
		}
	}
}
