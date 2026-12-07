package logging

import (
	"io"
	"os"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// InitLogger sends JSON logs at level (info if invalid) to stdout.
func InitLogger(level string) {
	InitLoggerTo(level, os.Stdout)
}

// InitLoggerTo sends JSON logs at level (info if invalid) to w; the command-line
// commands log to stderr and keep stdout for their report.
func InitLoggerTo(level string, w io.Writer) {
	logLevel, err := zerolog.ParseLevel(level)
	if err != nil {
		logLevel = zerolog.InfoLevel
	}

	log.Logger = zerolog.New(w).With().Timestamp().Logger().Level(logLevel)
}
