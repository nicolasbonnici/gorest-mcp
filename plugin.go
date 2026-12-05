package mcp

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/nicolasbonnici/gorest/database"
	"github.com/nicolasbonnici/gorest/logger"
	"github.com/nicolasbonnici/gorest/plugin"
	"github.com/nicolasbonnici/gorest/response"

	"github.com/nicolasbonnici/gorest-mcp/middleware"
)

const modulePath = "github.com/nicolasbonnici/gorest-mcp"

var (
	_ plugin.Plugin           = (*MCPPlugin)(nil)
	_ plugin.EndpointSetup    = (*MCPPlugin)(nil)
	_ plugin.Closer           = (*MCPPlugin)(nil)
	_ plugin.ManifestProvider = (*MCPPlugin)(nil)
)

type MCPPlugin struct {
	config      *Config
	db          database.Database
	logger      *slog.Logger
	mcpServer   *MCPServer
	limiter     *middleware.RateLimiter
	stopCleanup context.CancelFunc
}

// NewPlugin creates a new MCP plugin instance
func NewPlugin() plugin.Plugin {
	return &MCPPlugin{}
}

func (p *MCPPlugin) Name() string {
	return "mcp"
}

func (p *MCPPlugin) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Version: plugin.ModuleVersion(modulePath),
		GoREST:  ">=0.8.0 <0.9.0",
	}
}

func (p *MCPPlugin) Initialize(raw map[string]any) error {
	config, env, err := plugin.DecodeConfig[Config](raw)
	if err != nil {
		return fmt.Errorf("invalid MCP config: %w", err)
	}
	if env.DB == nil {
		return fmt.Errorf("database not found in config")
	}
	p.config, p.db, p.logger = config, env.DB, logger.Log

	if !config.Enabled {
		p.logger.Info("MCP plugin is disabled")
		return nil
	}

	mcpServer, err := NewMCPServer(config, p.db, p.logger)
	if err != nil {
		return fmt.Errorf("failed to initialize MCP server: %w", err)
	}
	p.mcpServer = mcpServer

	if config.RateLimit.Enabled {
		p.limiter = middleware.NewRateLimiter(config.RateLimit.RequestsPerMinute, config.RateLimit.Burst)
		ctx, cancel := context.WithCancel(context.Background())
		p.stopCleanup = cancel
		p.limiter.StartCleanupRoutine(ctx, 10*time.Minute)
	}
	return nil
}

func (p *MCPPlugin) SetupEndpoints(router fiber.Router) error {
	if p.config == nil || !p.config.Enabled {
		return nil
	}

	if p.limiter != nil {
		router.Get("/mcp", p.rateLimit, p.handleSSE)
	} else {
		router.Get("/mcp", p.handleSSE)
	}
	return nil
}

// Close stops the rate limiter's cleanup goroutine. gorest.Start calls it on
// shutdown through plugin.Closer.
func (p *MCPPlugin) Close(context.Context) error {
	if p.stopCleanup != nil {
		p.stopCleanup()
	}
	return nil
}

// rateLimit applies the configured per-caller budget to new SSE connections.
// The caller is keyed by user id when the host's auth middleware has run, and
// by IP otherwise, so an unauthenticated flood is limited too.
func (p *MCPPlugin) rateLimit(c fiber.Ctx) error {
	key, _ := c.Locals("user_id").(string)
	if key == "" {
		key = "ip:" + c.IP()
	}
	if !p.limiter.Allow(key) {
		return response.SendError(c, fiber.StatusTooManyRequests, "rate limit exceeded")
	}
	return c.Next()
}

func (p *MCPPlugin) handleSSE(c fiber.Ctx) error {
	return HandleSSE(c, p.mcpServer, p.config, p.logger)
}
