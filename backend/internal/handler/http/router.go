package http

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"smart-self-checkout/internal/config"
)

type RouterOption func(*routerConfig)

type routerConfig struct {
	corsAllowedOrigins string
	demoPayment        bool
	exit               *ExitHandler
}

func WithDemoPayment() RouterOption {
	return func(rc *routerConfig) { rc.demoPayment = true }
}

func WithExitSimulator(h *ExitHandler) RouterOption {
	return func(rc *routerConfig) { rc.exit = h }
}

func WithAllowedOrigins(origins string) RouterOption {
	return func(rc *routerConfig) {
		if origins != "" {
			rc.corsAllowedOrigins = origins
		}
	}
}

func NewRouter(
	cartHandler *CartHandler,
	orderHandler *OrderHandler,
	webhookHandler *WebhookHandler,
	opts ...RouterOption,
) http.Handler {
	cfg := &routerConfig{
		corsAllowedOrigins: "*",
	}
	for _, opt := range opts {
		opt(cfg)
	}

	r := chi.NewRouter()

	r.Use(RecovererMiddleware)
	r.Use(LoggerMiddleware)
	r.Use(CORSMiddleware(cfg.corsAllowedOrigins))

	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		RespondJSON(w, http.StatusOK, map[string]string{
			"status": "UP",
			"phase":  config.ApplicationPhase,
		})
	})

	r.Route("/api/v1", func(api chi.Router) {
		// Shopper Carts
		api.Post("/carts", cartHandler.CreateCart)
		api.Post("/carts/{id}/items", cartHandler.AddItem)
		api.Patch("/carts/{id}/items/{barcode}", cartHandler.UpdateItem)
		api.Delete("/carts/{id}/items/{barcode}", cartHandler.RemoveItem)
		api.Delete("/carts/{id}", cartHandler.AbandonCart)

		// Shopper Orders
		api.Post("/orders/checkout", orderHandler.Checkout)
		api.Get("/orders/{id}/status", orderHandler.GetStatus)
		api.Post("/orders/{id}/cancel", orderHandler.CancelOrder)
		if cfg.demoPayment {
			api.Post("/orders/{id}/pay", orderHandler.Pay)
		}
		if cfg.exit != nil {
			api.Get("/exit-simulator/products", cfg.exit.Products)
			api.Head("/exit-simulator/products", cfg.exit.HeadProducts)
			api.Post("/exit-simulator/preview", cfg.exit.Preview)
			api.Post("/exit-simulator/verify", cfg.exit.Verify)
			api.Head("/exit-simulator/verify", cfg.exit.HeadVerify)
		}

		// Payment Webhook
		api.Post("/webhooks/payment", webhookHandler.HandlePaymentWebhook)
	})

	return r
}
