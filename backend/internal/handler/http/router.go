package http

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

type RouterOption func(*routerConfig)

type routerConfig struct {
	corsAllowedOrigins string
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
			"phase":  "Phase 1: Smart Shopping",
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
		api.Post("/orders/{id}/pay", orderHandler.Pay) // Demo bypass

		// Payment Webhook
		api.Post("/webhooks/payment", webhookHandler.HandlePaymentWebhook)
	})

	return r
}
