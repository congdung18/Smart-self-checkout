package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"

	"smart-self-checkout/internal/adapter/vietqr"
	"smart-self-checkout/internal/config"
	handler "smart-self-checkout/internal/handler/http"
	"smart-self-checkout/internal/repository/postgres"
	"smart-self-checkout/internal/service"
)

func main() {
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatalf("Configuration validation failed: %v", err)
	}
	var vietqrOpts []vietqr.GeneratorOption
	if cfg.VietQRBaseURL != "" {
		vietqrOpts = append(vietqrOpts, vietqr.WithBaseURL(cfg.VietQRBaseURL))
	}
	vietqrAdapter := vietqr.NewGenerator(cfg.VietQRBankID, cfg.VietQRAccountNo, cfg.VietQRAccountName, vietqrOpts...)
	if err := vietqrAdapter.Validate(); err != nil {
		log.Fatalf("Configuration validation failed: %v", err)
	}
	log.Printf("Starting Smart Self-Checkout Backend (%s) [Env: %s]...", config.ApplicationPhase, cfg.Env)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 1. Initialize PostgreSQL Connection Pool
	pool, err := postgres.NewPool(ctx, cfg.DatabaseURL, &postgres.PoolConfig{
		MaxConns:        cfg.DBMaxConns,
		MinConns:        cfg.DBMinConns,
		MaxConnLifetime: cfg.DBMaxConnLifetime,
		MaxConnIdleTime: cfg.DBMaxConnIdleTime,
	})
	if err != nil {
		log.Fatalf("Database connection pool failed: %v", err)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		if cfg.IsStrict() {
			log.Fatalf("Database ping failed in strict mode: %v", err)
		}
		log.Printf("WARNING: Cannot ping database at %s: %v (running with limited capability)", redactDatabaseURL(cfg.DatabaseURL), err)
	} else {
		log.Println("PostgreSQL connection pool healthy and ready.")
	}

	// 2. Repositories & TxManager
	txManager := postgres.NewTxManager(pool)
	productRepo := postgres.NewProductRepository(pool)
	cartRepo := postgres.NewCartRepository(pool)
	orderRepo := postgres.NewOrderRepository(pool)
	paymentRepo := postgres.NewPaymentRepository(pool)

	// 3. Services (Configured via Functional Options)
	cartService := service.NewCartService(
		cartRepo,
		productRepo,
		service.WithDefaultStoreID(cfg.DefaultStoreID),
		service.WithCartTxManager(txManager),
	)
	paymentService := service.NewPaymentService(
		orderRepo,
		productRepo,
		paymentRepo,
		txManager,
		cfg.WebhookHMACSecret,
		service.WithExitQRSecret(cfg.ExitQRSigningSecret),
	)
	orderOpts := []service.OrderServiceOption{
		service.WithOrderTTL(cfg.OrderTTL),
		service.WithPaymentRepo(paymentRepo),
		service.WithPaymentFulfiller(paymentService),
	}
	if cfg.EnableExitSimulator {
		orderOpts = append(orderOpts, service.WithExitCheckout(cfg.DefaultStoreID, cfg.ExitMaxScanItems))
	}
	orderService := service.NewOrderService(
		orderRepo,
		cartRepo,
		productRepo,
		vietqrAdapter,
		txManager,
		cfg.ExitQRSigningSecret,
		orderOpts...,
	)

	// 4. TTL Background Worker
	ttlWorker := service.NewTTLWorker(
		orderRepo,
		cfg.TTLSweepInterval,
		service.WithSweepBatchSize(cfg.TTLSweepBatchSize),
	)
	ttlWorker.Start(ctx)

	// 5. Handlers & Router (Decoupled with Interfaces & Router Options)
	cartHandler := handler.NewCartHandler(cartService)
	orderHandler := handler.NewOrderHandler(orderService)
	webhookHandler := handler.NewWebhookHandler(paymentService)

	opts := []handler.RouterOption{handler.WithAllowedOrigins(cfg.CORSAllowedOrigins)}
	if cfg.EnableDemoPayment {
		opts = append(opts, handler.WithDemoPayment())
	}
	if cfg.EnableExitSimulator {
		exitService := service.NewExitService(postgres.NewExitRepository(pool), txManager,
			service.ExitServiceConfig{
				StoreID: cfg.DefaultStoreID, SigningSecret: cfg.ExitQRSigningSecret,
				QRTTL: cfg.ExitQRTTL, ScanMaxDuration: cfg.ExitScanMaxDuration,
				MaxScanItems: cfg.ExitMaxScanItems, TxTimeout: cfg.ExitTxTimeout,
			})
		opts = append(opts, handler.WithExitSimulator(handler.NewExitHandler(exitService)))
	}
	router := handler.NewRouter(cartHandler, orderHandler, webhookHandler, opts...)

	server := &http.Server{
		Addr:         ":" + cfg.Port,
		Handler:      router,
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
		IdleTimeout:  cfg.IdleTimeout,
	}

	go func() {
		log.Printf("Server listening on port :%s", cfg.Port)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Server ListenAndServe error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("Shutting down gracefully...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Fatalf("Server shutdown failed: %v", err)
	}
	ttlWorker.Wait()
	log.Println("Server gracefully stopped.")
}

func redactDatabaseURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "[redacted]"
	}
	return u.Redacted()
}
