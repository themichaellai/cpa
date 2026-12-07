package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"time"
	// Embed the IANA time zone database so time.LoadLocation does not depend on
	// the tzdata package being installed in the debian:bookworm base image.
	_ "time/tzdata"

	"github.com/jmoiron/sqlx"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	_ "github.com/mattn/go-sqlite3"
	"github.com/plaid/go-envvar/envvar"
	"github.com/sirupsen/logrus"
	dbpkg "github.com/themichaellai/cpa/server/db"
)

type envVars struct {
	DbPath     string `envvar:"DB_PATH"`
	CorsOrigin string `envvar:"CORS_ORIGIN"`
}

var log = logrus.New()

var bearerRegexp = regexp.MustCompile(`^[Bb]earer (.+)$`)

func parseAuthFromHeader(c echo.Context) (string, error) {
	auth := c.Request().Header.Get("Authorization")
	if auth == "" {
		return "", fmt.Errorf("no Authorization header")
	}

	matches := bearerRegexp.FindStringSubmatch(auth)
	if matches == nil {
		return "", UserError{
			internalMessage: "invalid authorization header",
			Message:         "unauthorized",
		}
	}
	return matches[1], nil
}

func logError(err error) {
	fields := logrus.Fields{
		"err": err,
	}
	var userErr UserError
	if errors.As(err, &userErr) {
		fmt.Println("internal message: ", userErr.internalMessage)
		fields["internal_message"] = userErr.internalMessage
	}
	log.WithFields(fields).Error("error in handler")
}

// requestLog mirrors the JSON line written by Echo's deprecated
// middleware.Logger default format, so request logs keep their shape.
type requestLog struct {
	Time         string `json:"time"`
	ID           string `json:"id"`
	RemoteIP     string `json:"remote_ip"`
	Host         string `json:"host"`
	Method       string `json:"method"`
	URI          string `json:"uri"`
	UserAgent    string `json:"user_agent"`
	Status       int    `json:"status"`
	Error        string `json:"error"`
	Latency      int64  `json:"latency"`
	LatencyHuman string `json:"latency_human"`
	BytesIn      int64  `json:"bytes_in"`
	BytesOut     int64  `json:"bytes_out"`
}

func requestLogger() echo.MiddlewareFunc {
	return middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
		LogLatency:       true,
		LogRemoteIP:      true,
		LogHost:          true,
		LogMethod:        true,
		LogURI:           true,
		LogRequestID:     true,
		LogUserAgent:     true,
		LogStatus:        true,
		LogError:         true,
		LogContentLength: true,
		LogResponseSize:  true,
		HandleError:      true,
		LogValuesFunc: func(c echo.Context, v middleware.RequestLoggerValues) error {
			entry := requestLog{
				Time:         time.Now().Format(time.RFC3339Nano),
				ID:           v.RequestID,
				RemoteIP:     v.RemoteIP,
				Host:         v.Host,
				Method:       v.Method,
				URI:          v.URI,
				UserAgent:    v.UserAgent,
				Status:       v.Status,
				Latency:      int64(v.Latency),
				LatencyHuman: v.Latency.String(),
				BytesOut:     v.ResponseSize,
			}
			if v.Error != nil {
				entry.Error = v.Error.Error()
			}
			entry.BytesIn, _ = strconv.ParseInt(v.ContentLength, 10, 64)
			line, err := json.Marshal(entry)
			if err != nil {
				return err
			}
			_, err = os.Stdout.Write(append(line, '\n'))
			return err
		},
	})
}

func setPragmas(db *sqlx.DB) {
	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA cache_size = 1000000000;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA temp_store = memory;",
	}

	for _, pragma := range pragmas {
		_, err := db.Exec(pragma)
		if err != nil {
			log.Fatalf("Error setting PRAGMA %s: %v", pragma, err)
		}
	}
}

func run() error {
	var env envVars
	if err := envvar.Parse(&env); err != nil {
		return fmt.Errorf("could not parse env vars: %w", err)
	}

	db, err := sqlx.Connect("sqlite3", fmt.Sprintf("%s?_txlock=immediate", env.DbPath))
	if err != nil {
		return fmt.Errorf("could not open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	setPragmas(db)

	e := echo.New()
	e.IPExtractor = extractClientIP

	e.Use(middleware.CORSWithConfig(middleware.CORSConfig{
		AllowOrigins: []string{env.CorsOrigin},
		AllowMethods: []string{http.MethodGet, http.MethodPost, http.MethodOptions},
		AllowHeaders: []string{"*"},
	}))

	// Request logging middleware
	e.Use(requestLogger())
	e.Use(middleware.Recover())

	// Health check route
	e.GET("/ping", func(c echo.Context) error {
		err := db.Get(new(int), "select 1")
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]interface{}{
				"message": "error",
			})
		}
		return c.JSON(http.StatusOK, map[string]interface{}{
			"message": "pong",
		})
	})

	e.OPTIONS("/push", func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	})

	e.POST("/push", func(c echo.Context) error {
		auth, err := parseAuthFromHeader(c)
		if err != nil {
			logError(err)
			return c.JSON(http.StatusUnauthorized, map[string]interface{}{
				"message": "unauthorized",
			})
		}

		var data pushRequest
		if err := c.Bind(&data); err != nil {
			log.WithFields(logrus.Fields{"err": err}).Error("error")
			return c.JSON(http.StatusBadRequest, map[string]interface{}{
				"message": "error",
			})
		}

		resp, err := push(c.Request().Context(), db, auth, data)
		if err != nil {
			logError(err)
			return c.JSON(http.StatusInternalServerError, map[string]interface{}{
				"message": "error",
			})
		}
		return c.JSON(http.StatusOK, resp)
	})

	e.OPTIONS("/pull", func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	})

	e.POST("/pull", func(c echo.Context) error {
		auth, err := parseAuthFromHeader(c)
		if err != nil {
			logError(err)
			return c.JSON(http.StatusUnauthorized, map[string]interface{}{
				"message": "unauthorized",
			})
		}

		var data pullRequest
		if err := c.Bind(&data); err != nil {
			log.WithFields(logrus.Fields{"err": err}).Error("error")
			return c.JSON(http.StatusBadRequest, map[string]interface{}{
				"message": "error",
			})
		}

		resp, err := pull(c.Request().Context(), db, auth, data)
		if err != nil {
			logError(err)
			return c.JSON(http.StatusInternalServerError, map[string]interface{}{
				"message": "error",
			})
		}
		return c.JSON(http.StatusOK, resp)
	})

	e.OPTIONS("/stats", func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	})

	e.GET("/stats", func(c echo.Context) error {
		stats, err := runInTransaction(c.Request().Context(), db, func(tx *sqlx.Tx) (dbpkg.UsageStats, bool, error) {
			stats, err := dbpkg.GetGlobalUsageStats(c.Request().Context(), tx)
			if err != nil {
				return dbpkg.UsageStats{}, false, err
			}
			return stats, false, nil
		})
		if err != nil {
			logError(err)
			return c.JSON(http.StatusInternalServerError, map[string]interface{}{
				"message": "error",
			})
		}
		return c.JSON(http.StatusOK, stats)
	})

	// Start server on 0.0.0.0:8080, serving HTTP/1.1 and cleartext HTTP/2
	// (h2c with prior knowledge), which Fly's proxy uses (h2_backend = true).
	e.Server.Protocols = new(http.Protocols)
	e.Server.Protocols.SetHTTP1(true)
	e.Server.Protocols.SetUnencryptedHTTP2(true)
	return e.Start(":8080")
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "backfill-utc":
			if err := runBackfillUtc(); err != nil {
				fmt.Fprintln(os.Stderr, "backfill-utc:", err)
				os.Exit(1)
			}
			return
		default:
			fmt.Fprintf(os.Stderr, "unknown command %q (known: backfill-utc)\n", os.Args[1])
			os.Exit(2)
		}
	}
	if err := run(); err != nil {
		panic(err)
	}
}
