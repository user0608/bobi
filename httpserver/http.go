package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"go.uber.org/fx"
)

type HttpApiConfig struct {
	Address string `mapstructure:"address"`
	LogFmt  string `mapstructure:"log_fmt"`
}

type ServerParams struct {
	fx.In
	Routes        []Route            `group:"http-api-routes"`
	MiddlResolver MiddlewareResolver `optional:"true"`
}

func NewServer(p ServerParams) *echo.Echo {
	server := echo.New()

	server.Use(middleware.RequestID())
	server.Use(middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
		HandleError:      true,
		LogMethod:        true,
		LogURIPath:       true,
		LogStatus:        true,
		LogLatency:       true,
		LogRemoteIP:      true,
		LogRequestID:     true,
		LogHost:          true,
		LogContentLength: true,
		LogResponseSize:  true,
		LogValuesFunc:    logRequest,
	}))
	server.Use(middleware.Recover())
	server.Use(middleware.CORS("*"))

	for _, route := range p.Routes {
		routeMiddlewares := []echo.MiddlewareFunc{}
		if p.MiddlResolver != nil {
			routeMiddlewares = p.MiddlResolver.Resolve(route)
		}
		server.Add(route.GetMethod(), route.GetPath(), route.HandleRequest, routeMiddlewares...)
	}

	return server
}

func logRequest(c *echo.Context, v middleware.RequestLoggerValues) error {
	logger := c.Logger()
	attrs := []slog.Attr{
		slog.String("method", v.Method),
		slog.String("uri", v.URIPath),
		slog.Int("status", v.Status),
	}
	addString := func(key, value string) {
		if value != "" {
			attrs = append(attrs, slog.String(key, value))
		}
	}
	if _, json := logger.Handler().(*slog.JSONHandler); json {
		attrs = append(attrs, slog.Float64("latency_ms", v.Latency.Seconds()*1000))
		addString("host", v.Host)
		addString("bytes_in", v.ContentLength)
		if v.ResponseSize >= 0 {
			attrs = append(attrs, slog.Int64("bytes_out", v.ResponseSize))
		}
	} else {
		attrs = append(attrs, slog.Duration("latency", v.Latency))
	}
	addString("remote_ip", v.RemoteIP)
	addString("request_id", v.RequestID)

	level, msg := slog.LevelInfo, "REQUEST"
	if v.Error != nil {
		level, msg = slog.LevelError, "REQUEST_ERROR"
		addString("error", v.Error.Error())
	}
	logger.LogAttrs(c.Request().Context(), level, msg, attrs...)
	return nil
}

var Module = fx.Module("http-server",
	fx.Provide(NewServer),
)

func StartWebServer(
	lc fx.Lifecycle,
	e *echo.Echo,
	c HttpApiConfig,
) {

	switch c.LogFmt {
	case "json":
		e.Logger = slog.New(slog.NewJSONHandler(os.Stdout, nil))
	default:
		e.Logger = slog.New(slog.NewTextHandler(os.Stdout, nil))
	}

	server := http.Server{
		Addr:    c.Address,
		Handler: e,
	}

	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			address := server.Addr
			if address == "" {
				address = ":http"
			}

			listener, err := net.Listen("tcp", address)
			if err != nil {
				return err
			}

			go func() {
				slog.Info("Starting HTTP server", "address", server.Addr)

				if err := server.Serve(listener); err != nil &&
					!errors.Is(err, http.ErrServerClosed) {
					slog.Error("HTTP server error", "error", err)
				}
			}()

			return nil
		},

		OnStop: func(ctx context.Context) error {

			shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()

			if err := server.Shutdown(shutdownCtx); err != nil {
				slog.Error("Error shutting down HTTP server", "error", err)
				return err
			}

			slog.Info("HTTP server stopped successfully")
			return nil
		},
	})
}
