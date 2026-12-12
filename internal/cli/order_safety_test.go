package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// dryRunBody runs a command with --dry-run and returns the planned body.
func dryRunBody(t *testing.T, h *harness, args ...string) string {
	t.Helper()
	if code := h.run(append(args, "--dry-run")...); code != ExitOK {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	var out struct {
		Request struct {
			Body json.RawMessage `json:"body"`
		} `json:"request"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout = %s", h.stdout.String())
	}
	return string(out.Request.Body)
}

func TestPositionCloseKeepsOtherSideOpen(t *testing.T) {
	h := newHarness(t, okJSON(`{}`))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--long-units", "ALL"}, `{"longUnits":"ALL","shortUnits":"NONE"}`},
		{[]string{"--short-units", "5"}, `{"longUnits":"NONE","shortUnits":"5"}`},
		{[]string{"--long-units", "2", "--short-units", "ALL"}, `{"longUnits":"2","shortUnits":"ALL"}`},
	} {
		got := dryRunBody(t, h, append([]string{"position", "close", "--instrument", "EUR_USD"}, tc.args...)...)
		if got != tc.want {
			t.Errorf("%v: body = %s, want %s", tc.args, got, tc.want)
		}
	}
	if h.calls.Load() != 0 {
		t.Error("dry run contacted the server")
	}
}

func TestTradeCloseUnits(t *testing.T) {
	h := newHarness(t, okJSON(`{}`))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, `{"units":"ALL"}`},
		{[]string{"--units", "ALL"}, `{"units":"ALL"}`},
		{[]string{"--units", "5"}, `{"units":"5"}`},
	} {
		if got := dryRunBody(t, h, append([]string{"trade", "close", "--trade", "42"}, tc.args...)...); got != tc.want {
			t.Errorf("%v: body = %s, want %s", tc.args, got, tc.want)
		}
	}
	if code := h.run("trade", "close", "--trade", "42", "--units", "", "--dry-run"); code != ExitUsage {
		t.Errorf("empty --units: exit %d, stdout %s", code, h.stdout.String())
	}
	if h.stdout.Len() != 0 || h.calls.Load() != 0 {
		t.Errorf("empty --units produced output %q or calls %d", h.stdout.String(), h.calls.Load())
	}
}

func TestEntryOrderGtdTimeAndTimeInForce(t *testing.T) {
	h := newHarness(t, okJSON(`{}`))
	base := []string{"order", "limit", "--instrument", "EUR_USD", "--units", "1", "--price", "1.2", "--time-in-force", "GTD"}
	for _, bad := range []string{"tomorrow", "2026-12-31", "", "2030-01-02T12:00:00+09:60", "2030-01-02T12:00:00+24:00", "2030-01-02T9:00:00Z", "2030-01-02T12:00:00,5Z"} {
		if code := h.run(append(base, "--gtd-time", bad, "--dry-run")...); code != ExitUsage {
			t.Errorf("--gtd-time %q: exit %d", bad, code)
		}
	}
	got := dryRunBody(t, h, append(base, "--gtd-time", "2030-01-02T12:04:05.5+09:00")...)
	if !strings.Contains(got, `"gtdTime":"2030-01-02T03:04:05.5Z"`) {
		t.Errorf("body = %s", got)
	}
	if code := h.run("order", "limit", "--instrument", "EUR_USD", "--units", "1", "--price", "1.2", "--time-in-force", "GTD", "--dry-run"); code != ExitUsage {
		t.Errorf("GTD without --gtd-time: exit %d", code)
	}
	mit := []string{"order", "market-if-touched", "--instrument", "EUR_USD", "--units", "1", "--price", "1.2", "--time-in-force"}
	for _, tif := range []string{"IOC", "FOK"} {
		if code := h.run(append(mit, tif, "--dry-run")...); code != ExitUsage {
			t.Errorf("market-if-touched %s: exit %d", tif, code)
		}
	}
	if got := dryRunBody(t, h, append(mit, "GFD")...); !strings.Contains(got, `"timeInForce":"GFD"`) {
		t.Errorf("body = %s", got)
	}
	if got := dryRunBody(t, h, "order", "market", "--instrument", "EUR_USD", "--units", "1", "--time-in-force", "IOC"); !strings.Contains(got, `"timeInForce":"IOC"`) {
		t.Errorf("body = %s", got)
	}
	if h.calls.Load() != 0 {
		t.Error("dry run contacted the server")
	}
}

func TestRawOrderUnitsLimit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cmd      []string
		body     string
		limit    string
		wantCode int
	}{
		{"over limit", nil, `{"type":"MARKET","instrument":"EUR_USD","units":"200"}`, "100", ExitPolicy},
		{"case variant", nil, `{"type":"MARKET","instrument":"EUR_USD","units":"200","Units":"1"}`, "100", ExitUsage},
		{"case variant without limit", nil, `{"type":"MARKET","instrument":"EUR_USD","units":"1","Units":"1"}`, "", ExitUsage},
		{"duplicate units", nil, `{"type":"MARKET","instrument":"EUR_USD","units":"1","units":"200"}`, "100", ExitUsage},
		{"lone case variant", nil, `{"type":"MARKET","instrument":"EUR_USD","Units":"200"}`, "100", ExitPolicy},
		{"null units", []string{"order", "replace", "--order", "7"}, `{"type":"LIMIT","instrument":"EUR_USD","price":"1.1","units":null}`, "100", ExitPolicy},
		{"empty units", nil, `{"type":"MARKET","instrument":"EUR_USD","units":""}`, "100", ExitPolicy},
		{"missing units", nil, `{"type":"MARKET","instrument":"EUR_USD"}`, "100", ExitPolicy},
		{"missing units non-string type", nil, `{"type":1}`, "100", ExitPolicy},
		{"missing units unknown type", nil, `{"type":"FIXED_PRICE"}`, "100", ExitPolicy},
		{"numeric units over limit", nil, `{"type":"MARKET","instrument":"EUR_USD","units":200}`, "100", ExitPolicy},
		{"numeric units within limit", nil, `{"type":"MARKET","instrument":"EUR_USD","units":50}`, "100", ExitOK},
		{"within limit", nil, `{"order":{"type":"MARKET","instrument":"EUR_USD","units":"-100"}}`, "100", ExitOK},
		{"dependent order without units", nil, `{"type":"TAKE_PROFIT","tradeID":"1","price":"1.1"}`, "100", ExitOK},
		{"duplicate wrapper", nil, `{"order":{"type":"MARKET"},"order":{"type":"LIMIT"}}`, "", ExitUsage},
		{"wrapper not an object", nil, `{"order":null}`, "", ExitUsage},
		{"no limit", nil, `{"type":"MARKET","instrument":"EUR_USD","units":"1000000"}`, "", ExitOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, okJSON(`{}`))
			if tc.limit != "" {
				h.env[EnvMaxOrderUnits] = tc.limit
			}
			cmd := tc.cmd
			if cmd == nil {
				cmd = []string{"order", "create"}
			}
			if code := h.run(append(cmd, "--body", tc.body, "--dry-run")...); code != tc.wantCode {
				t.Errorf("exit %d, want %d (stderr %s)", code, tc.wantCode, h.stderr.String())
			}
			if h.calls.Load() != 0 {
				t.Error("dry run contacted the server")
			}
		})
	}
}

func TestEmptyResponseBodyFails(t *testing.T) {
	for _, body := range []string{"", "   "} {
		h := newHarness(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
		if code := h.run("account", "list"); code == ExitOK {
			t.Errorf("body %q: exit 0", body)
		}
		if h.stdout.Len() != 0 {
			t.Errorf("body %q: stdout = %s", body, h.stdout.String())
		}
	}
}
