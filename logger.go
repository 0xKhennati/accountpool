package accountpool

import (
	"io"
	"os"
	"time"

	"github.com/rs/zerolog"
)

// LoggerConfig holds configuration for creating a logger
type LoggerConfig struct {
	Level      zerolog.Level // Log level (Debug, Info, Warn, Error)
	Output     io.Writer     // Where to write logs (os.Stdout, os.Stderr, file, etc.)
	Pretty     bool          // Whether to use pretty console output
	TimeFormat string        // Time format for logs
	Service    string        // Service name to add to all logs
}

// NewLogger creates a new zerolog.Logger with the specified configuration
// This is a convenience function for users who want to create a logger for AccountPool
func NewLogger(config LoggerConfig) zerolog.Logger {
	// Set defaults
	if config.Output == nil {
		config.Output = os.Stdout
	}
	if config.TimeFormat == "" {
		config.TimeFormat = time.RFC3339
	}
	if config.Level == zerolog.NoLevel {
		config.Level = zerolog.InfoLevel
	}

	var logger zerolog.Logger

	if config.Pretty {
		// Create pretty console writer
		consoleWriter := zerolog.ConsoleWriter{
			Out:        config.Output,
			TimeFormat: config.TimeFormat,
		}
		logger = zerolog.New(consoleWriter)
	} else {
		// Create structured JSON logger
		logger = zerolog.New(config.Output)
	}

	// Set level and create context with timestamp
	context := logger.Level(config.Level).With().Timestamp()

	// Add service name if provided
	if config.Service != "" {
		context = context.Str("service", config.Service)
	}

	return context.Logger()
}

// NewDefaultLogger creates a logger with sensible defaults for development
func NewDefaultLogger() zerolog.Logger {
	return NewLogger(LoggerConfig{
		Level:      zerolog.InfoLevel,
		Output:     os.Stdout,
		Pretty:     true,
		TimeFormat: "15:04:05",
		Service:    "",
	})
}

// NewProductionLogger creates a logger optimized for production use
func NewProductionLogger(service string) zerolog.Logger {
	return NewLogger(LoggerConfig{
		Level:      zerolog.InfoLevel,
		Output:     os.Stdout,
		Pretty:     false, // JSON format for production
		TimeFormat: time.RFC3339,
		Service:    service,
	})
}
