package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

// resolveGetenv returns a lookup function that applies OANDA_* values from the
// env file over process environment defaults while keeping fail-closed policy
// guardrails, OANDA_ENVIRONMENT, OANDA_ACCOUNT_ID, OANDA_API_URL, and
// OANDA_STREAM_URL from the process environment and never mixing token sources.
func (a *App) resolveGetenv() (func(string) string, error) {
	path, explicit := envFilePath(a.Getenv)
	if path == "" {
		return a.Getenv, nil
	}
	fileEnv, err := loadEnvFile(path, explicit)
	if err != nil {
		return nil, err
	}
	if len(fileEnv) == 0 {
		return a.Getenv, nil
	}
	fileHasToken := hasTokenSource(fileEnv)
	return func(k string) string {
		if isPolicyGuardrail(k) || isProcessPreferred(k) {
			// Presence, not non-emptiness, pins these keys to the
			// process: an explicitly cleared value selects the default
			// its consumer derives from empty (built-in host, practice
			// environment, required-account error, no guardrail, no
			// limit) and must not fall through to the env file.
			if v := a.Getenv(k); v != "" || a.hasProcessEnv(k) {
				return v
			}
			return fileEnv[k]
		}
		if fileHasToken && isTokenSource(k) {
			return fileEnv[k]
		}
		if v, ok := fileEnv[k]; ok {
			return v
		}
		return a.Getenv(k)
	}, nil
}

// hasProcessEnv reports whether k is present in the process environment,
// including when set to an empty value. When LookupEnv is nil (a bare test
// App), every key reports absent, so resolution falls back to the env file.
func (a *App) hasProcessEnv(k string) bool {
	if a.LookupEnv != nil {
		_, ok := a.LookupEnv(k)
		return ok
	}
	return false
}

func isPolicyGuardrail(k string) bool {
	return k == EnvReadOnly || k == EnvRequirePlan || k == EnvMaxOrderUnits
}

// isProcessPreferred reports keys bound to the target account, environment,
// or API host: when the process env sets them, the env file must not redirect
// the target or where the token is sent.
func isProcessPreferred(k string) bool {
	return k == EnvEnvironment || k == EnvAccount || k == EnvAPIURL || k == EnvStreamURL
}

func isTokenSource(k string) bool {
	return k == EnvToken || k == EnvTokenFile || k == EnvTokenCommand
}

func hasTokenSource(env map[string]string) bool {
	return env[EnvToken] != "" || env[EnvTokenFile] != "" || env[EnvTokenCommand] != ""
}

func envFilePath(getenv func(string) string) (string, bool) {
	if p := strings.TrimSpace(getenv(EnvEnvFile)); p != "" {
		return p, true
	}
	if xdg := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "oandactl", "oandactl.env"), false
	}
	if home := strings.TrimSpace(getenv("HOME")); home != "" {
		return filepath.Join(home, ".config", "oandactl", "oandactl.env"), false
	}
	return "", false
}

func loadEnvFile(path string, explicit bool) (map[string]string, error) {
	f, err := os.Open(filepath.Clean(path)) // #nosec G304 -- operator-configured env file, permission-checked below
	if err != nil {
		if !explicit && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, usagef("cannot open env file: %v", err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, usagef("env file must be a regular file")
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		return nil, &PolicyError{Msg: fmt.Sprintf("env file %s is accessible by other users (mode %04o); run: chmod 600 %s", path, st.Mode().Perm(), path)}
	}
	return parseEnvFile(f)
}

func parseEnvFile(r io.Reader) (map[string]string, error) {
	const limit = 64 << 10
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, usagef("cannot read env file: %v", err)
	}
	if len(b) > limit {
		return nil, usagef("env file exceeds 64 KiB")
	}
	// A UTF-8 BOM would otherwise corrupt the first key and silently drop
	// that assignment, including a fail-closed policy guardrail.
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	vals := map[string]string{}
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSuffix(line, "\r")
		// Unicode trim: a leading NBSP from a copied line must not
		// leave a stray prefix on the key, as TrimSpace did before.
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		// Shell-style `export` prefix: separator is any run of blanks.
		s = stripExportPrefix(s)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			// A line that looks like an OANDA_* assignment but cannot
			// be parsed must fail closed, never be silently dropped.
			if looksLikeOandaKey(s) {
				return nil, usagef("malformed env file line %d: missing '='", i+1)
			}
			continue
		}
		k = strings.TrimSpace(k)
		if !isEnvKey(k) {
			if looksLikeOandaKey(k) {
				return nil, usagef("malformed env file line %d: invalid key", i+1)
			}
			continue
		}
		if !strings.HasPrefix(k, "OANDA_") {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		} else if strings.ContainsFunc(v, unicode.IsSpace) {
			// An unquoted value carrying blanks (typically a trailing
			// comment) is ambiguous; fail closed instead of guessing.
			return nil, usagef("malformed env file line %d: unquoted value contains whitespace", i+1)
		}
		if v == "" {
			continue
		}
		vals[k] = v
	}
	return vals, nil
}

// stripExportPrefix removes a shell-style `export` prefix followed by a
// run of Unicode blanks. A bare `export`, or a key that merely starts
// with those letters (`exportOANDA...`), is returned unchanged.
func stripExportPrefix(s string) string {
	rest, found := strings.CutPrefix(s, "export")
	if !found || rest == "" {
		return s
	}
	if r, _ := utf8.DecodeRuneInString(rest); !unicode.IsSpace(r) {
		return s
	}
	return strings.TrimLeftFunc(rest, unicode.IsSpace)
}

// looksLikeOandaKey reports whether s could be an OANDA_* key as typed
// loosely: it starts with `OANDA`, followed by nothing or a `_` or `-`
// (a mistyped separator such as `OANDA-READ_ONLY`). Callers pass the
// line with blanks and any `export` prefix already stripped.
func looksLikeOandaKey(s string) bool {
	if !strings.HasPrefix(s, "OANDA") {
		return false
	}
	rest := s[len("OANDA"):]
	return rest == "" || strings.ContainsAny(rest, "_-")
}

func isEnvKey(k string) bool {
	if k == "" {
		return false
	}
	for i, c := range []byte(k) {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c == '_':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}
