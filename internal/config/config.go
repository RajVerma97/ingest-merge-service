package config

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/helpers"
	"github.com/RajVerma97/golang-boilerplate/internal/logger"
)

type Config struct {
	Environment string
	Server      ServerConfig
	Database    DatabaseConfig
	Logger      LoggerConfig
	Ingest      IngestConfig
	Tracing     TracingConfig
}

type ServerConfig struct {
	Port            string
	ShutdownTimeout time.Duration
}

type DatabaseConfig struct {
	// URLRaw is DATABASE_URL when set; it overrides the discrete DB_* fields.
	URLRaw   string
	Host     string
	Port     string
	User     string
	Password string
	Name     string
	SSLMode  string
	MaxConns int
	Timeout  time.Duration
}

type LoggerConfig struct {
	LogLevel string
	Format   string
}

// TracingConfig is loaded from standard OTEL_* environment variables.
type TracingConfig struct {
	ServiceName  string
	OTLPEndpoint string
	SampleRatio  float64
	Disabled     bool
}

// IngestConfig bounds how an ingest run talks to a source and how much work a
// single run may do. They exist so a buggy source or paginator cannot loop
// forever.
type IngestConfig struct {
	HTTPTimeout    time.Duration
	MaxRetries     int
	RetryBackoff   time.Duration
	MaxPages       int
	PageLimit      int // 0 = omit the limit parameter and let the source decide
	SourcePriority map[string]int
}

func Load() Config {
	return Config{
		Environment: helpers.GetEnv("APP_ENV", logger.EnvProduction),
		Server: ServerConfig{
			Port:            helpers.GetEnv("PORT", "8080"),
			ShutdownTimeout: helpers.GetEnv("SERVER_SHUTDOWN_TIMEOUT", 8*time.Second),
		},
		Database: DatabaseConfig{
			URLRaw:   helpers.GetEnv("DATABASE_URL", ""),
			Host:     helpers.GetEnv("DB_HOST", "localhost"),
			Port:     helpers.GetEnv("DB_PORT", "5432"),
			User:     helpers.GetEnv("DB_USER", "postgres"),
			Password: helpers.GetEnv("DB_PASSWORD", "postgres"),
			Name:     helpers.GetEnv("DB_NAME", "app"),
			SSLMode:  helpers.GetEnv("DB_SSLMODE", "disable"),
			MaxConns: helpers.GetEnv("DB_MAX_CONNS", 10),
			Timeout:  helpers.GetEnv("DB_TIMEOUT", 5*time.Second),
		},
		Logger: LoggerConfig{
			LogLevel: helpers.GetEnv("LOG_LEVEL", logger.LevelInfo),
			Format:   helpers.GetEnv("LOG_FORMAT", logger.FormatJSON),
		},
		Ingest: IngestConfig{
			HTTPTimeout:    helpers.GetEnv("SOURCE_HTTP_TIMEOUT", 10*time.Second),
			MaxRetries:     helpers.GetEnv("SOURCE_MAX_RETRIES", 3),
			RetryBackoff:   helpers.GetEnv("SOURCE_RETRY_BACKOFF", 200*time.Millisecond),
			MaxPages:       helpers.GetEnv("MAX_PAGES_PER_RUN", 500),
			PageLimit:      helpers.GetEnv("SOURCE_PAGE_LIMIT", 0),
			SourcePriority: parsePriorities(helpers.GetEnv("SOURCE_PRIORITIES", "alpha:10,beta:20")),
		},
		Tracing: TracingConfig{
			ServiceName: helpers.GetEnv("OTEL_SERVICE_NAME", "golang-boilerplate"),
			OTLPEndpoint: helpers.GetEnv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
				helpers.GetEnv("OTEL_EXPORTER_OTLP_ENDPOINT", "")),
			SampleRatio: helpers.GetEnv("OTEL_TRACES_SAMPLER_ARG", 1.0),
			Disabled:    helpers.GetEnv("OTEL_SDK_DISABLED", false),
		},
	}
}

func (d DatabaseConfig) URL() string {
	if strings.TrimSpace(d.URLRaw) != "" {
		return d.URLRaw
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(d.User, d.Password),
		Host:     net.JoinHostPort(d.Host, d.Port),
		Path:     d.Name,
		RawQuery: url.Values{"sslmode": {d.SSLMode}}.Encode(),
	}
	return u.String()
}

// parsePriorities parses "name:10,other:20". Entries that are malformed are
// skipped; unknown sources get priority 0, so it is safe to leave unset.
func parsePriorities(value string) map[string]int {
	out := map[string]int{}
	for _, item := range strings.Split(value, ",") {
		name, num, ok := strings.Cut(strings.TrimSpace(item), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		priority, err := strconv.Atoi(strings.TrimSpace(num))
		if name == "" || err != nil {
			continue
		}
		out[name] = priority
	}
	return out
}

// RedactedDatabaseURL returns the database URL with the password masked, for
// startup logs.
func (d DatabaseConfig) RedactedDatabaseURL() string {
	u, err := url.Parse(d.URL())
	if err != nil {
		return fmt.Sprintf("unparseable database url: %v", err)
	}
	return u.Redacted()
}
