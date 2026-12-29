package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

// Config bundles every operator-supplied input. Loading from env is split
// from validation so tests can inject Config{} literals.
type Config struct {
	Token    string
	DBPath   string
	LogLevel string // debug|info|warn|error

	// Chat summarization via Pi/OMP with DeepSeek V4 Flash. The Pi
	// binary must be on $PATH and the model selector is fully qualified.
	// PIBinary defaults to "omp"; PIModel defaults to
	// "deepseek/deepseek-v4-flash". The bot always starts with summarization
	// enabled (the Pi binary is validated at startup); no API keys are
	// accepted from BidloBot config - the Pi CLI carries its own credential.
	PIBinary    string
	PIModel     string
	piBinarySet bool
	piModelSet  bool

	// Instagram repost egress. Instagram is blocked outright on some ISPs
	// and many posts answer an anonymous client with a login wall, so the
	// yt-dlp download accepts an optional proxy and a Netscape-format
	// cookie jar. Both empty - the default - mean a direct, anonymous
	// request; the bot starts either way and a blocked egress only sends
	// Instagram links into the deferred queue.
	InstagramProxy   string
	InstagramCookies string

	// Required: the Telegram user id of the bot owner. Only this user may
	// add the bot to a supergroup; any non-owner add triggers an immediate
	// LeaveChat. Must be a positive int64. Zero rejects all admission.
	BotOwnerID int64

	// Captcha for new chat members (opt-in). Raw strings are kept beside
	// parsed values so --check-config fails closed on typos.
	CaptchaEnabledRaw string
	CaptchaEnabled    bool
	CaptchaTimeoutRaw string
	CaptchaTimeout    time.Duration

	// Birthday greetings (opt-in). The daily job reads the Telegram
	// profile birth date via getChat and posts one greeting per chat.
	BirthdayEnabledRaw string
	BirthdayEnabled    bool
}

// loadConfig reads Config from environment without performing validation.
// Validation happens in [Config.Validate] so the operator can also call
// it via --check-config.
func loadConfig() Config {
	captchaTimeoutRaw := envOr("CAPTCHA_TIMEOUT", "1m")
	captchaTimeout, _ := time.ParseDuration(captchaTimeoutRaw)

	captchaRaw := os.Getenv("CAPTCHA_ENABLED")
	captchaEnabled, _ := parseBoolStrict(captchaRaw, false)

	birthdayRaw := os.Getenv("BIRTHDAY_ENABLED")
	birthdayEnabled, _ := parseBoolStrict(birthdayRaw, false)

	piBinRaw, piBinSet := os.LookupEnv("PI_BINARY")
	piBinary := strings.TrimSpace(piBinRaw)
	if !piBinSet {
		piBinary = "omp"
	}

	piModelRaw, piModelSet := os.LookupEnv("PI_MODEL")
	piModel := strings.TrimSpace(piModelRaw)
	if !piModelSet {
		piModel = "deepseek/deepseek-v4-flash"
	}

	return Config{
		Token:    os.Getenv("TG_BOT_TOKEN"),
		DBPath:   envOr("DB_PATH", "./data"),
		LogLevel: envOr("LOG_LEVEL", "info"),

		PIBinary:    piBinary,
		PIModel:     piModel,
		piBinarySet: piBinSet,
		piModelSet:  piModelSet,

		InstagramProxy:   envOr("INSTAGRAM_PROXY", ""),
		InstagramCookies: envOr("INSTAGRAM_COOKIES", ""),

		BotOwnerID: parseOwnerID(os.Getenv("BOT_OWNER_ID")),

		CaptchaEnabledRaw: captchaRaw,
		CaptchaEnabled:    captchaEnabled,
		CaptchaTimeoutRaw: captchaTimeoutRaw,
		CaptchaTimeout:    captchaTimeout,

		BirthdayEnabledRaw: birthdayRaw,
		BirthdayEnabled:    birthdayEnabled,
	}
}

// parseOwnerID parses BOT_OWNER_ID as an int64. A non-positive or
// unparseable value returns 0 so Validate can flag it uniformly.
func parseOwnerID(raw string) int64 {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

func parseBoolStrict(raw string, fallback bool) (bool, error) {
	v := strings.TrimSpace(strings.ToLower(raw))
	switch v {
	case "":
		return fallback, nil
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean %q (want true|false|1|0|yes|no|on|off)", raw)
	}
}

// tokenRegexp mirrors telego's accepted token format: numeric bot id,
// colon, then 35+ chars of [A-Za-z0-9_-].
//
// We validate up-front so a typo in a deployment env file fails fast at
// startup rather than producing a confusing 401 from Telegram on the
// first GetMe.
var tokenRegexp = regexp.MustCompile(`^\d+:[A-Za-z0-9_-]{35,}$`)

// Validate returns nil when c is internally consistent. Errors are joined
// so --check-config can dump every problem in one run rather than fixing
// one at a time.
func (c Config) Validate() error {
	var errs []error

	if c.Token == "" {
		errs = append(errs, errors.New("TG_BOT_TOKEN is required"))
	} else if !tokenRegexp.MatchString(c.Token) {
		errs = append(errs, errors.New("TG_BOT_TOKEN: format must match `\\d+:[A-Za-z0-9_-]{35,}`"))
	}

	if c.DBPath == "" {
		errs = append(errs, errors.New("DB_PATH is empty"))
	} else if err := validateDBPath(c.DBPath); err != nil {
		errs = append(errs, fmt.Errorf("DB_PATH: %w", err))
	}

	switch strings.ToLower(c.LogLevel) {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("LOG_LEVEL: must be one of debug|info|warn|error, got %q", c.LogLevel))
	}

	if c.piBinarySet && strings.TrimSpace(c.PIBinary) == "" {
		errs = append(errs, errors.New("PI_BINARY: must not be empty when set"))
	}
	if c.piModelSet && strings.TrimSpace(c.PIModel) == "" {
		errs = append(errs, errors.New("PI_MODEL: must not be empty when set"))
	}

	if c.CaptchaEnabledRaw != "" {
		if _, err := parseBoolStrict(c.CaptchaEnabledRaw, false); err != nil {
			errs = append(errs, fmt.Errorf("CAPTCHA_ENABLED: %w", err))
		}
	}
	if c.BirthdayEnabledRaw != "" {
		if _, err := parseBoolStrict(c.BirthdayEnabledRaw, false); err != nil {
			errs = append(errs, fmt.Errorf("BIRTHDAY_ENABLED: %w", err))
		}
	}

	if c.CaptchaEnabled {
		// CaptchaTimeout is parsed in loadConfig; a zero value means the
		// raw string did not parse. Range 1m..30m: below 1m a human
		// can't answer, above 30m the mute window is needlessly long.
		switch {
		case c.CaptchaTimeout <= 0:
			errs = append(errs, fmt.Errorf("CAPTCHA_TIMEOUT: invalid duration %q", c.CaptchaTimeoutRaw))
		case c.CaptchaTimeout < time.Minute || c.CaptchaTimeout > 30*time.Minute:
			errs = append(errs, fmt.Errorf("CAPTCHA_TIMEOUT: must be 1m..30m, got %q", c.CaptchaTimeoutRaw))
		}
	}

	if c.BotOwnerID <= 0 {
		errs = append(errs, errors.New("BOT_OWNER_ID is required: positive int64 Telegram user ID"))
	}

	// Both Instagram egress settings are optional; only an explicitly
	// supplied bad value is an error. Without the check a typo would
	// surface as every Instagram repost landing in the deferred queue.
	if c.InstagramProxy != "" {
		if err := validateProxyURL(c.InstagramProxy); err != nil {
			errs = append(errs, fmt.Errorf("INSTAGRAM_PROXY: %w", err))
		}
	}
	if c.InstagramCookies != "" {
		info, err := os.Stat(c.InstagramCookies)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("INSTAGRAM_COOKIES: %w", err))
		case info.IsDir():
			errs = append(errs, fmt.Errorf("INSTAGRAM_COOKIES: %s is a directory, want a Netscape cookie file", c.InstagramCookies))
		}
	}

	if len(errs) == 0 {
		return nil
	}
	return errors.Join(errs...)
}

// validateProxyURL accepts the schemes yt-dlp's --proxy understands. A
// proxy string without a host is always a typo: the download would fail
// for every link instead of failing loudly at startup.
func validateProxyURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("not a URL: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks4", "socks4a", "socks5", "socks5h":
	default:
		return fmt.Errorf("unsupported scheme %q (want http|https|socks4|socks4a|socks5|socks5h)", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("missing host")
	}
	return nil
}

// validateDBPath ensures DBPath exists and is writable, or that its
// parent exists and is writable so MkdirAll can succeed.
func validateDBPath(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve absolute: %w", err)
	}
	info, err := os.Stat(abs)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s exists and is not a directory", abs)
		}
		return checkWritable(abs)
	}
	if !os.IsNotExist(err) {
		return fmt.Errorf("stat %s: %w", abs, err)
	}
	parent := filepath.Dir(abs)
	if pinfo, perr := os.Stat(parent); perr == nil && pinfo.IsDir() {
		return checkWritable(parent)
	}
	return fmt.Errorf("neither %s nor its parent %s exists", abs, parent)
}

// checkWritable creates and removes a temporary marker to prove that
// the bot will be able to open data/bidlobot.db.
func checkWritable(dir string) error {
	probe, err := os.CreateTemp(dir, ".bidlobot-write-probe-*")
	if err != nil {
		return fmt.Errorf("write probe in %s: %w", dir, err)
	}
	name := probe.Name()
	probe.Close()
	if err := os.Remove(name); err != nil {
		return fmt.Errorf("write probe %s: created but could not remove: %w", name, err)
	}
	return nil
}

// VersionMetadata holds the build identity used by --version and
// /version. version/commit are typically populated via -ldflags
// "-X main.version=... -X main.commit=...". When unset we fall back
// to runtime/debug.ReadBuildInfo, which works for `go install` builds
// from a clean checkout.
type VersionMetadata struct {
	Version   string
	Commit    string
	BuildTime string
	GoVersion string
}

// versionFromRuntime reads runtime/debug.ReadBuildInfo and merges it
// with optional ldflags overrides.
func versionFromRuntime(version, commit string) VersionMetadata {
	v := VersionMetadata{
		Version: version,
		Commit:  commit,
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		v.GoVersion = info.GoVersion
		if v.Version == "" || v.Version == "(devel)" {
			v.Version = info.Main.Version
		}
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				if v.Commit == "" {
					v.Commit = s.Value
				}
			case "vcs.time":
				v.BuildTime = s.Value
			}
		}
	}
	if v.Version == "" {
		v.Version = "unknown"
	}
	return v
}

// String formats the metadata as a single human-readable banner suitable
// for --version output.
func (v VersionMetadata) String() string {
	parts := []string{"bidlobot version=" + v.Version}
	if v.Commit != "" {
		short := v.Commit
		if len(short) > 12 {
			short = short[:12]
		}
		parts = append(parts, "commit="+short)
	}
	if v.BuildTime != "" {
		parts = append(parts, "built="+v.BuildTime)
	}
	if v.GoVersion != "" {
		parts = append(parts, "go="+v.GoVersion)
	}
	return strings.Join(parts, " ")
}
