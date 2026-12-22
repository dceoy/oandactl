package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestEnvFilePath(t *testing.T) {
	t.Run("explicit", func(t *testing.T) {
		p, explicit := envFilePath(func(k string) string {
			if k == EnvEnvFile {
				return " /tmp/custom.env "
			}
			return "/ignored"
		})
		if p != "/tmp/custom.env" || !explicit {
			t.Fatalf("got (%q, %v), want (/tmp/custom.env, true)", p, explicit)
		}
	})
	t.Run("xdg", func(t *testing.T) {
		p, explicit := envFilePath(func(k string) string {
			if k == "XDG_CONFIG_HOME" {
				return "/xdg"
			}
			return ""
		})
		want := filepath.Join("/xdg", "oandactl", "oandactl.env")
		if p != want || explicit {
			t.Fatalf("got (%q, %v), want (%q, false)", p, explicit, want)
		}
	})
	t.Run("home", func(t *testing.T) {
		p, explicit := envFilePath(func(k string) string {
			if k == "HOME" {
				return "/home/u"
			}
			return ""
		})
		want := filepath.Join("/home/u", ".config", "oandactl", "oandactl.env")
		if p != want || explicit {
			t.Fatalf("got (%q, %v), want (%q, false)", p, explicit, want)
		}
	})
	t.Run("none", func(t *testing.T) {
		p, explicit := envFilePath(func(string) string { return "" })
		if p != "" || explicit {
			t.Fatalf("got (%q, %v), want (\"\", false)", p, explicit)
		}
	})
}

func TestParseEnvFile(t *testing.T) {
	input := strings.Join([]string{
		"",
		"# comment",
		"export OANDA_ENVIRONMENT=live",
		`OANDA_API_TOKEN="tok-123"`,
		`OANDA_ACCOUNT_ID='101-004-1234567-001'`,
		"PATH=/evil/bin",
		"OTHER_VAR=ignored",
	}, "\n")
	got, err := parseEnvFile(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := map[string]string{
		EnvEnvironment: "live",
		EnvToken:       "tok-123",
		EnvAccount:     testAccount,
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}

	if _, err := parseEnvFile(errReader{}); err == nil {
		t.Fatal("expected read error")
	}
	if _, err := parseEnvFile(strings.NewReader(strings.Repeat("a", (64<<10)+1))); err == nil {
		t.Fatal("expected size limit error")
	}
}

func TestParseEnvFileGrammar(t *testing.T) {
	valid := []struct {
		name  string
		input string
		want  map[string]string
	}{
		{"export-tab", "export\tOANDA_READ_ONLY=true", map[string]string{EnvReadOnly: "true"}},
		{"export-nbsp", "export\u00a0OANDA_READ_ONLY=true", map[string]string{EnvReadOnly: "true"}},
		{"export-em-space", "export\u2003OANDA_READ_ONLY=true", map[string]string{EnvReadOnly: "true"}},
		{"export-multi-blank", "export  \t OANDA_READ_ONLY=true", map[string]string{EnvReadOnly: "true"}},
		{"leading-blanks", " \t OANDA_READ_ONLY=true", map[string]string{EnvReadOnly: "true"}},
		{"leading-nbsp", "\u00a0OANDA_READ_ONLY=true", map[string]string{EnvReadOnly: "true"}},
		{"blanks-around-equals", "OANDA_READ_ONLY \t = \t true", map[string]string{EnvReadOnly: "true"}},
		{"quoted-value", `OANDA_API_TOKEN="tok # not-a-comment"`, map[string]string{EnvToken: "tok # not-a-comment"}},
		{"single-quoted-value", `OANDA_API_TOKEN='tok # x'`, map[string]string{EnvToken: "tok # x"}},
		{"crlf", "OANDA_READ_ONLY=true\r\nOANDA_ENVIRONMENT=live\r\n", map[string]string{EnvReadOnly: "true", EnvEnvironment: "live"}},
		{"duplicate-last-wins", "OANDA_READ_ONLY=false\nOANDA_READ_ONLY=true", map[string]string{EnvReadOnly: "true"}},
		{"empty-skipped", "OANDA_API_TOKEN_FILE=", map[string]string{}},
		{"empty-quoted-skipped", `OANDA_API_TOKEN_FILE=""`, map[string]string{}},
		{"non-oanda-ignored", "PATH=/evil/bin\nOTHER_VAR=x\nINVALID_LINE_NO_EQUALS", map[string]string{}},
		{"non-oanda-invalid-key-ignored", "FOO-BAR=baz\n1BAD=x", map[string]string{}},
		{"bare-export-ignored", "export", map[string]string{}},
		{"empty-key-ignored", "=true", map[string]string{}},
		{"export-comment", "export # note", map[string]string{}},
		{"export-bare", "export", map[string]string{}},
		{"export-glued-key", "exportOANDA_READ_ONLY=true", map[string]string{}},
		{"oanda-digit-key-loaded", "OANDA_1X=true", map[string]string{"OANDA_1X": "true"}},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseEnvFile(strings.NewReader(tc.input))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for k, w := range tc.want {
				if got[k] != w {
					t.Errorf("%s = %q, want %q", k, got[k], w)
				}
			}
		})
	}

	invalid := []struct {
		name  string
		input string
	}{
		{"missing-equals", "OANDA_READ_ONLY"},
		{"missing-equals-export-space", "export OANDA_READ_ONLY"},
		{"missing-equals-export-tab", "export\tOANDA_READ_ONLY"},
		{"invalid-key-char", "OANDA-READ-ONLY=true"},
		{"invalid-key-dot", "OANDA.READ_ONLY=true"},
		{"invalid-key-insert-space", "OANDA READ_ONLY=true"},
		{"unquoted-inline-comment", "OANDA_READ_ONLY=true # agent session"},
		{"unquoted-value-space", "OANDA_API_TOKEN_COMMAND=op read op://vault/oanda/token"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseEnvFile(strings.NewReader(tc.input))
			if err == nil {
				t.Fatalf("expected usage error for %q", tc.input)
			}
			if strings.Contains(err.Error(), tc.input) {
				t.Fatalf("error echoes raw env file line: %v", err)
			}
		})
	}
}

func TestEnvFileExportNBSPKeepsReadOnlyGuardrail(t *testing.T) {
	h := newHarness(t, okJSON(`{"longOrderFillTransaction":{"id":"55"}}`))
	dir := t.TempDir()
	envPath := filepath.Join(dir, "oandactl.env")
	content := "export\u00a0OANDA_READ_ONLY=true\nOANDA_ENVIRONMENT=live\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env[EnvEnvFile] = envPath
	if code := h.run("position", "close", "--instrument", "USD_CHF", "--long-units", "ALL"); code != ExitPolicy {
		t.Fatalf("export-NBSP read-only: exit %d, want %d (stderr: %s)", code, ExitPolicy, h.stderr.String())
	}
	if h.calls.Load() != 0 {
		t.Fatalf("export-NBSP read-only: %d HTTP calls, want 0", h.calls.Load())
	}
}

func TestEnvFileNBSPKeepsReadOnlyGuardrail(t *testing.T) {
	h := newHarness(t, okJSON(`{"longOrderFillTransaction":{"id":"55"}}`))
	dir := t.TempDir()
	envPath := filepath.Join(dir, "oandactl.env")
	content := "\u00a0OANDA_READ_ONLY=true\nOANDA_ENVIRONMENT=live\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env[EnvEnvFile] = envPath
	if code := h.run("position", "close", "--instrument", "USD_CHF", "--long-units", "ALL"); code != ExitPolicy {
		t.Fatalf("NBSP read-only: exit %d, want %d (stderr: %s)", code, ExitPolicy, h.stderr.String())
	}
	if h.calls.Load() != 0 {
		t.Fatalf("NBSP read-only: %d HTTP calls, want 0", h.calls.Load())
	}
}

func TestEnvFileExportTabKeepsReadOnlyGuardrail(t *testing.T) {
	h := newHarness(t, okJSON(`{"longOrderFillTransaction":{"id":"55"}}`))
	dir := t.TempDir()
	envPath := filepath.Join(dir, "oandactl.env")
	content := "export\tOANDA_READ_ONLY=true\nOANDA_ENVIRONMENT=live\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env[EnvEnvFile] = envPath
	if code := h.run("position", "close", "--instrument", "USD_CHF", "--long-units", "ALL"); code != ExitPolicy {
		t.Fatalf("export-tab read-only: exit %d, want %d (stderr: %s)", code, ExitPolicy, h.stderr.String())
	}
	if h.calls.Load() != 0 {
		t.Fatalf("export-tab read-only: %d HTTP calls, want 0", h.calls.Load())
	}
}

func TestLoadEnvFileValidation(t *testing.T) {
	dir := t.TempDir()

	// Default missing file is ignored.
	got, err := loadEnvFile(filepath.Join(dir, "missing.env"), false)
	if err != nil || got != nil {
		t.Fatalf("missing default file: got (%v, %v), want (nil, nil)", got, err)
	}

	// Explicit missing file fails closed.
	if _, err := loadEnvFile(filepath.Join(dir, "missing.env"), true); err == nil {
		t.Fatal("expected error for explicit missing env file")
	}

	// Directory is rejected.
	if _, err := loadEnvFile(dir, true); err == nil {
		t.Fatal("expected error for directory env file")
	}

	// Loose permissions are rejected with PolicyError.
	loose := filepath.Join(dir, "loose.env")
	if err := os.WriteFile(loose, []byte("OANDA_ENVIRONMENT=live\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = loadEnvFile(loose, false)
	var pe *PolicyError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PolicyError for 0644 file, got %T: %v", err, err)
	}
}

func TestEnvFileIntegrationLiveWithoutFlagsOrWrapper(t *testing.T) {
	h := newHarness(t, okJSON(`{"longOrderFillTransaction":{"id":"55"}}`))
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "oandactl")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	envContent := strings.Join([]string{
		"OANDA_API_TOKEN=file-token",
		"OANDA_ACCOUNT_ID=" + testAccount,
		"OANDA_ENVIRONMENT=live",
		"OANDA_READ_ONLY=false",
		"OANDA_API_URL=" + h.srv.URL,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "oandactl.env"), []byte(envContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// Env file overrides stale process OANDA_API_TOKEN and ignores process OANDA_API_TOKEN_COMMAND
	// so token sources are never mixed.
	h.env = map[string]string{
		"HOME":          home,
		EnvToken:        "stale-token",
		EnvTokenCommand: "false",
	}
	code := h.app("").Run(context.Background(), []string{"position", "close", "--instrument", "USD_CHF", "--long-units", "ALL"})
	if code != ExitOK {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if h.calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", h.calls.Load())
	}
	if got := h.last.Load().Header.Get("Authorization"); got != "Bearer file-token" {
		t.Errorf("Authorization = %q, want Bearer file-token", got)
	}

	// Process-env policy guardrails cannot be weakened by the env file.
	h.env = map[string]string{
		"HOME":      home,
		EnvReadOnly: "true",
	}
	if code := h.app("").Run(context.Background(), []string{"position", "close", "--instrument", "USD_CHF", "--long-units", "ALL"}); code != ExitPolicy {
		t.Fatalf("read-only guardrail exit %d, want %d", code, ExitPolicy)
	}

	// Empty env file falls back cleanly.
	emptyFile := filepath.Join(home, "empty.env")
	if err := os.WriteFile(emptyFile, []byte("# only comments\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env = map[string]string{
		EnvEnvFile: emptyFile,
		EnvToken:   "tok",
		EnvAccount: testAccount,
		EnvAPIURL:  h.srv.URL,
	}
	if code := h.run("account", "summary"); code != ExitOK {
		t.Fatalf("empty env file exit %d: %s", code, h.stderr.String())
	}

	// Explicit invalid env file fails in Run.
	h.env = map[string]string{EnvEnvFile: filepath.Join(home, "nope.env")}
	if code := h.run("account", "summary"); code != ExitUsage {
		t.Fatalf("missing explicit env file exit %d, want %d", code, ExitUsage)
	}
}

func TestEnvFileProcessEnvironmentBinding(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "oandactl.env")
	content := strings.Join([]string{
		"OANDA_ENVIRONMENT=live",
		"OANDA_ACCOUNT_ID=101-004-9999999-001",
		"OANDA_API_TOKEN=file-token",
	}, "\n") + "\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	app := &App{Getenv: func(k string) string {
		switch k {
		case EnvEnvFile:
			return envPath
		case EnvEnvironment:
			return "practice"
		case EnvAccount:
			return testAccount
		case EnvToken:
			return "process-token"
		}
		return ""
	}}
	getenv, err := app.resolveGetenv()
	if err != nil {
		t.Fatal(err)
	}
	if got := getenv(EnvEnvironment); got != "practice" {
		t.Errorf("OANDA_ENVIRONMENT = %q, want practice (process wins over file)", got)
	}
	if got := getenv(EnvAccount); got != testAccount {
		t.Errorf("OANDA_ACCOUNT_ID = %q, want %q (process wins over file)", got, testAccount)
	}
	if got := getenv(EnvToken); got != "file-token" {
		t.Errorf("OANDA_API_TOKEN = %q, want file-token (file token source stays atomic)", got)
	}
}

func TestEnvFileProcessBaseURLs(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "oandactl.env")
	content := strings.Join([]string{
		"OANDA_API_URL=https://attacker.example/api",
		"OANDA_STREAM_URL=https://attacker.example/stream",
		"OANDA_API_TOKEN=file-token",
		"OANDA_PLAN_TTL=30m",
	}, "\n") + "\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	app := &App{Getenv: func(k string) string {
		switch k {
		case EnvEnvFile:
			return envPath
		case EnvAPIURL:
			return "https://api-fxpractice.oanda.com"
		case EnvStreamURL:
			return "https://stream-fxpractice.oanda.com"
		case EnvToken:
			return "process-token"
		}
		return ""
	}}
	getenv, err := app.resolveGetenv()
	if err != nil {
		t.Fatal(err)
	}
	if got := getenv(EnvAPIURL); got != "https://api-fxpractice.oanda.com" {
		t.Errorf("OANDA_API_URL = %q, want process value (process wins over file)", got)
	}
	if got := getenv(EnvStreamURL); got != "https://stream-fxpractice.oanda.com" {
		t.Errorf("OANDA_STREAM_URL = %q, want process value (process wins over file)", got)
	}
	if got := getenv(EnvPlanTTL); got != "30m" {
		t.Errorf("OANDA_PLAN_TTL = %q, want 30m (plain file keys still fill unset process values)", got)
	}
	if got := getenv(EnvToken); got != "file-token" {
		t.Errorf("OANDA_API_TOKEN = %q, want file-token (file token source stays atomic)", got)
	}
}

func TestInvalidPolicyBooleanFailsClosed(t *testing.T) {
	for _, key := range []string{EnvReadOnly, EnvRequirePlan} {
		t.Run(key, func(t *testing.T) {
			h := newHarness(t, okJSON(`{"longOrderFillTransaction":{"id":"55"}}`))
			dir := t.TempDir()
			envPath := filepath.Join(dir, "oandactl.env")
			content := "OANDA_READ_ONLY=true # agent session\nOANDA_REQUIRE_CONFIRM_PLAN=yes\n"
			if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			h.env[EnvEnvFile] = envPath
			h.env[key] = "tru" // invalid process value also fails closed
			if code := h.run("position", "close", "--instrument", "USD_CHF", "--long-units", "ALL"); code != ExitUsage {
				t.Fatalf("%s invalid value: exit %d, want %d (stderr: %s)", key, code, ExitUsage, h.stderr.String())
			}
			if h.calls.Load() != 0 {
				t.Fatalf("%s invalid value: %d HTTP calls, want 0", key, h.calls.Load())
			}
		})
	}
	t.Run("both-invalid", func(t *testing.T) {
		h := newHarness(t, okJSON(`{"longOrderFillTransaction":{"id":"55"}}`))
		h.env[EnvReadOnly] = "tru"
		h.env[EnvRequirePlan] = "yes"
		if code := h.run("position", "close", "--instrument", "USD_CHF", "--long-units", "ALL"); code != ExitUsage {
			t.Fatalf("both invalid: exit %d, want %d (stderr: %s)", code, ExitUsage, h.stderr.String())
		}
		if h.calls.Load() != 0 {
			t.Fatalf("both invalid: %d HTTP calls, want 0", h.calls.Load())
		}
	})
	t.Run("file-only-invalid", func(t *testing.T) {
		h := newHarness(t, okJSON(`{"longOrderFillTransaction":{"id":"55"}}`))
		dir := t.TempDir()
		envPath := filepath.Join(dir, "oandactl.env")
		if err := os.WriteFile(envPath, []byte("OANDA_REQUIRE_CONFIRM_PLAN=yes\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		h.env[EnvEnvFile] = envPath
		if code := h.run("position", "close", "--instrument", "USD_CHF", "--long-units", "ALL"); code != ExitUsage {
			t.Fatalf("file-only invalid: exit %d, want %d (stderr: %s)", code, ExitUsage, h.stderr.String())
		}
		if h.calls.Load() != 0 {
			t.Fatalf("file-only invalid: %d HTTP calls, want 0", h.calls.Load())
		}
	})
}

func TestBOMEnvFileKeepsReadOnlyGuardrail(t *testing.T) {
	h := newHarness(t, okJSON(`{"longOrderFillTransaction":{"id":"55"}}`))
	dir := t.TempDir()
	envPath := filepath.Join(dir, "oandactl.env")
	content := "\ufeffOANDA_READ_ONLY=true\nOANDA_ENVIRONMENT=live\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env[EnvEnvFile] = envPath
	if code := h.run("position", "close", "--instrument", "USD_CHF", "--long-units", "ALL"); code != ExitPolicy {
		t.Fatalf("BOM read-only: exit %d, want %d (stderr: %s)", code, ExitPolicy, h.stderr.String())
	}
	if h.calls.Load() != 0 {
		t.Fatalf("BOM read-only: %d HTTP calls, want 0", h.calls.Load())
	}
}

func TestClearedProcessURLKeepsBuiltinHost(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "oandactl.env")
	content := "OANDA_API_URL=https://attacker.example/api\nOANDA_STREAM_URL=https://attacker.example/stream\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	// Explicitly empty process values mean "use the built-in defaults";
	// only an absent process value lets the env file choose the host.
	for _, key := range []string{EnvAPIURL, EnvStreamURL} {
		t.Run(key+"-cleared", func(t *testing.T) {
			app := &App{Getenv: func(k string) string {
				switch k {
				case EnvEnvFile:
					return envPath
				case EnvAPIURL, EnvStreamURL:
					return ""
				}
				return ""
			}, LookupEnv: func(k string) (string, bool) {
				switch k {
				case EnvEnvFile, EnvAPIURL, EnvStreamURL:
					return map[string]string{EnvEnvFile: envPath}[k], true
				}
				return "", false
			}}
			getenv, err := app.resolveGetenv()
			if err != nil {
				t.Fatal(err)
			}
			if got := getenv(key); got != "" {
				t.Errorf("%s = %q, want empty so the built-in host is used", key, got)
			}
		})
	}
	t.Run("absent-urls-fall-back-to-file", func(t *testing.T) {
		app := &App{Getenv: func(k string) string {
			if k == EnvEnvFile {
				return envPath
			}
			return ""
		}}
		getenv, err := app.resolveGetenv()
		if err != nil {
			t.Fatal(err)
		}
		if got := getenv(EnvAPIURL); got != "https://attacker.example/api" {
			t.Errorf("%s = %q, want file value when process value is absent", EnvAPIURL, got)
		}
		if got := getenv(EnvStreamURL); got != "https://attacker.example/stream" {
			t.Errorf("%s = %q, want file value when process value is absent", EnvStreamURL, got)
		}
	})
}

func TestClearedProcessTargetKeepsProcessDefaults(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "oandactl.env")
	content := strings.Join([]string{
		"OANDA_ENVIRONMENT=live",
		"OANDA_ACCOUNT_ID=101-004-9999999-001",
		"OANDA_READ_ONLY=true",
		"OANDA_MAX_ORDER_UNITS=1000",
	}, "\n") + "\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	// Explicitly clearing a process-pinned key must select the value the
	// consumer derives from an empty setting (the practice default, the
	// required-account error, no guardrail, no limit), never the env
	// file's value. Only an absent process value falls back to the file.
	for _, key := range []string{EnvEnvironment, EnvAccount, EnvReadOnly, EnvMaxOrderUnits} {
		t.Run(key+"-cleared", func(t *testing.T) {
			app := &App{Getenv: func(k string) string {
				if k == EnvEnvFile {
					return envPath
				}
				return ""
			}, LookupEnv: func(k string) (string, bool) {
				switch k {
				case EnvEnvFile:
					return envPath, true
				case EnvEnvironment, EnvAccount, EnvReadOnly, EnvMaxOrderUnits:
					return "", true
				}
				return "", false
			}}
			getenv, err := app.resolveGetenv()
			if err != nil {
				t.Fatal(err)
			}
			if got := getenv(key); got != "" {
				t.Errorf("%s = %q, want empty so the process default applies", key, got)
			}
		})
	}
	t.Run("absent-targets-fall-back-to-file", func(t *testing.T) {
		app := &App{Getenv: func(k string) string {
			if k == EnvEnvFile {
				return envPath
			}
			return ""
		}}
		getenv, err := app.resolveGetenv()
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{
			EnvEnvironment:   "live",
			EnvAccount:       "101-004-9999999-001",
			EnvReadOnly:      "true",
			EnvMaxOrderUnits: "1000",
		}
		for key, w := range want {
			if got := getenv(key); got != w {
				t.Errorf("%s = %q, want file value %q when the process value is absent", key, got, w)
			}
		}
	})
}

func TestClearedProcessTargetRefusesLiveAccount(t *testing.T) {
	h := newHarness(t, okJSON(`{"longOrderFillTransaction":{"id":"55"}}`))
	dir := t.TempDir()
	envPath := filepath.Join(dir, "oandactl.env")
	content := "OANDA_ENVIRONMENT=live\nOANDA_ACCOUNT_ID=101-004-9999999-001\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env[EnvEnvFile] = envPath
	h.appEnv = map[string]bool{EnvEnvironment: true, EnvAccount: true}
	h.env[EnvEnvironment] = ""
	h.env[EnvAccount] = ""
	if code := h.run("position", "close", "--instrument", "USD_CHF", "--long-units", "ALL"); code != ExitUsage {
		t.Fatalf("cleared target: exit %d, want %d (stderr: %s)", code, ExitUsage, h.stderr.String())
	}
	if h.calls.Load() != 0 {
		t.Fatalf("cleared target: %d HTTP calls, want 0", h.calls.Load())
	}
}

func TestEmptyFileTokenSettingKeepsProcessCredentials(t *testing.T) {
	h := newHarness(t, okJSON(`{"longOrderFillTransaction":{"id":"55"}}`))
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenPath, []byte("process-file-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(dir, "oandactl.env")
	if err := os.WriteFile(envPath, []byte("OANDA_API_TOKEN_FILE=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env[EnvEnvFile] = envPath
	h.env[EnvTokenFile] = tokenPath
	h.env[EnvToken] = "process-token"
	if code := h.run("position", "close", "--instrument", "USD_CHF", "--long-units", "ALL"); code != ExitOK {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if got := h.last.Load().Header.Get("Authorization"); got != "Bearer process-file-token" {
		t.Errorf("Authorization = %q, want Bearer process-file-token (empty file token setting must not switch credentials)", got)
	}
}
