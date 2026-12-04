package service

import (
	"context"
	"log"
	"sync"
	"time"

	"smart-self-checkout/internal/domain"
)

type TTLWorkerOption func(*TTLWorker)

// WithSweepBatchSize tùy biến kích thước batch đơn hàng xử lý mỗi lần quét
func WithSweepBatchSize(batchSize int) TTLWorkerOption {
	return func(w *TTLWorker) {
		if batchSize > 0 {
			w.batchSize = batchSize
		}
	}
}

type TTLWorker struct {
	orderRepo domain.OrderRepository
	interval  time.Duration
	batchSize int
	wg        sync.WaitGroup
}

func NewTTLWorker(orderRepo domain.OrderRepository, interval time.Duration, opts ...TTLWorkerOption) *TTLWorker {
	if interval <= 0 {
		interval = domain.DefaultTTLSweepInterval
	}
	w := &TTLWorker{
		orderRepo: orderRepo,
		interval:  interval,
		batchSize: domain.DefaultTTLSweepBatchSize,
	}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

func (w *TTLWorker) Start(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				log.Println("[TTL Worker] stopping background sweeper...")
				return
			case <-ticker.C:
				w.sweep(ctx)
			}
		}
	}()
}

// Wait đợi goroutine TTLWorker kết thúc sạch trước khi đóng pool DB
func (w *TTLWorker) Wait() {
	w.wg.Wait()
}

func (w *TTLWorker) sweep(ctx context.Context) {
	expiredOrders, err := w.orderRepo.GetExpiredPendingOrders(ctx, time.Now(), w.batchSize)
	if err != nil {
		log.Printf("[TTL Worker] sweep query error: %v", err)
		return
	}

	for _, o := range expiredOrders {
		updated, err := w.orderRepo.MarkExpiredIfPending(ctx, o.ID)
		if err != nil {
			log.Printf("[TTL Worker] failed to mark order %s as expired: %v", o.ID, err)
		} else if updated {
			log.Printf("[TTL Worker] marked order %s as EXPIRED", o.ID)
		}
	}
}
