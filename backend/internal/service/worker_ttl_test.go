package service_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"smart-self-checkout/internal/domain"
	"smart-self-checkout/internal/service"
)

type ttlMockOrderRepo struct {
	mu          sync.Mutex
	orders      map[string]*domain.Order
	queryErr    error
	failID      string
	lastLimit   int
	sweepCalled chan struct{}
}

func newTTLMockOrderRepo() *ttlMockOrderRepo {
	return &ttlMockOrderRepo{
		orders:      make(map[string]*domain.Order),
		sweepCalled: make(chan struct{}, 10),
	}
}

func (m *ttlMockOrderRepo) CreateOrder(ctx context.Context, order *domain.Order, items []domain.OrderItem) error {
	return nil
}

func (m *ttlMockOrderRepo) GetByID(ctx context.Context, orderID string) (*domain.Order, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if o, ok := m.orders[orderID]; ok {
		copyOrder := *o
		return &copyOrder, nil
	}
	return nil, domain.ErrOrderNotFound
}

func (m *ttlMockOrderRepo) GetByIdempotencyKey(ctx context.Context, key string) (*domain.Order, error) {
	return nil, domain.ErrOrderNotFound
}

func (m *ttlMockOrderRepo) GetWithItems(ctx context.Context, orderID string) (*domain.Order, []domain.OrderItem, error) {
	return nil, nil, domain.ErrOrderNotFound
}

func (m *ttlMockOrderRepo) GetWithItemsForUpdate(ctx context.Context, orderID string) (*domain.Order, []domain.OrderItem, error) {
	return nil, nil, domain.ErrOrderNotFound
}

func (m *ttlMockOrderRepo) UpdateStatus(ctx context.Context, orderID string, status domain.OrderStatus, paidAt *time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failID != "" && orderID == m.failID {
		return errors.New("simulated update failure")
	}
	o, ok := m.orders[orderID]
	if !ok {
		return domain.ErrOrderNotFound
	}
	o.Status = status
	o.PaidAt = paidAt
	return nil
}

func (m *ttlMockOrderRepo) MarkExpiredIfPending(ctx context.Context, orderID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failID != "" && orderID == m.failID {
		return false, errors.New("simulated update failure")
	}
	o, ok := m.orders[orderID]
	if !ok || o.Status != domain.StatusPending {
		return false, nil
	}
	o.Status = domain.StatusExpired
	return true, nil
}

func (m *ttlMockOrderRepo) GetExpiredPendingOrders(ctx context.Context, now time.Time, limit int) ([]*domain.Order, error) {
	m.mu.Lock()
	m.lastLimit = limit
	err := m.queryErr
	var expired []*domain.Order
	if err == nil {
		for _, o := range m.orders {
			if o.Status == domain.StatusPending && now.After(o.ExpiresAt) {
				copyOrder := *o
				expired = append(expired, &copyOrder)
				if limit > 0 && len(expired) >= limit {
					break
				}
			}
		}
	}
	m.mu.Unlock()

	select {
	case m.sweepCalled <- struct{}{}:
	default:
	}

	if err != nil {
		return nil, err
	}
	return expired, nil
}

func TestTTLWorker_SweepsExpiredBatchAndStopsOnCancel(t *testing.T) {
	repo := newTTLMockOrderRepo()
	now := time.Now()
	repo.orders["ORD-EXP-1"] = &domain.Order{ID: "ORD-EXP-1", Status: domain.StatusPending, ExpiresAt: now.Add(-2 * time.Minute)}
	repo.orders["ORD-EXP-2"] = &domain.Order{ID: "ORD-EXP-2", Status: domain.StatusPending, ExpiresAt: now.Add(-1 * time.Minute)}
	repo.orders["ORD-EXP-3"] = &domain.Order{ID: "ORD-EXP-3", Status: domain.StatusPending, ExpiresAt: now.Add(-30 * time.Second)}
	repo.orders["ORD-ACTIVE"] = &domain.Order{ID: "ORD-ACTIVE", Status: domain.StatusPending, ExpiresAt: now.Add(5 * time.Minute)}
	repo.orders["ORD-PAID"] = &domain.Order{ID: "ORD-PAID", Status: domain.StatusPaid, ExpiresAt: now.Add(-5 * time.Minute)}
	repo.orders["ORD-CANCEL"] = &domain.Order{ID: "ORD-CANCEL", Status: domain.StatusCancelled, ExpiresAt: now.Add(-5 * time.Minute)}

	worker := service.NewTTLWorker(repo, 15*time.Millisecond, service.WithSweepBatchSize(2), service.WithSweepBatchSize(0))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	worker.Start(ctx)

	// Wait for at least 2 sweeps so batch size 2 covers all 3 expired orders
	for i := 0; i < 3; i++ {
		select {
		case <-repo.sweepCalled:
		case <-time.After(1 * time.Second):
			t.Fatalf("timed out waiting for TTL sweep %d", i+1)
		}
	}
	cancel()
	worker.Wait()

	repo.mu.Lock()
	defer repo.mu.Unlock()
	if repo.lastLimit != 2 {
		t.Errorf("expected batch size 2 (ignoring 0 override), got %d", repo.lastLimit)
	}
	for _, id := range []string{"ORD-EXP-1", "ORD-EXP-2", "ORD-EXP-3"} {
		if repo.orders[id].Status != domain.StatusExpired {
			t.Errorf("expected %s to be EXPIRED, got %s", id, repo.orders[id].Status)
		}
	}
	if repo.orders["ORD-ACTIVE"].Status != domain.StatusPending {
		t.Errorf("expected ORD-ACTIVE to remain PENDING, got %s", repo.orders["ORD-ACTIVE"].Status)
	}
	if repo.orders["ORD-PAID"].Status != domain.StatusPaid {
		t.Errorf("expected ORD-PAID to remain PAID, got %s", repo.orders["ORD-PAID"].Status)
	}
	if repo.orders["ORD-CANCEL"].Status != domain.StatusCancelled {
		t.Errorf("expected ORD-CANCEL to remain CANCELLED, got %s", repo.orders["ORD-CANCEL"].Status)
	}
}

func TestTTLWorker_HandlesRepoErrorsGracefully(t *testing.T) {
	repo := newTTLMockOrderRepo()
	now := time.Now()
	repo.queryErr = errors.New("transient db error")
	repo.orders["ORD-EXP-OK"] = &domain.Order{ID: "ORD-EXP-OK", Status: domain.StatusPending, ExpiresAt: now.Add(-1 * time.Minute)}
	repo.orders["ORD-EXP-FAIL"] = &domain.Order{ID: "ORD-EXP-FAIL", Status: domain.StatusPending, ExpiresAt: now.Add(-2 * time.Minute)}
	repo.failID = "ORD-EXP-FAIL"

	worker := service.NewTTLWorker(repo, 15*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	worker.Start(ctx)

	// First sweep fails query
	select {
	case <-repo.sweepCalled:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for initial failing sweep")
	}

	// Clear query error; UpdateStatus error on ORD-EXP-FAIL must not stop ORD-EXP-OK from expiring
	repo.mu.Lock()
	repo.queryErr = nil
	repo.mu.Unlock()

	deadline := time.After(1 * time.Second)
	for {
		o, _ := repo.GetByID(context.Background(), "ORD-EXP-OK")
		if o.Status == domain.StatusExpired {
			break
		}
		select {
		case <-repo.sweepCalled:
		case <-deadline:
			t.Fatalf("expected ORD-EXP-OK to expire even after UpdateStatus error on ORD-EXP-FAIL")
		}
	}

	failOrder, _ := repo.GetByID(context.Background(), "ORD-EXP-FAIL")
	if failOrder.Status != domain.StatusPending {
		t.Errorf("expected ORD-EXP-FAIL to stay PENDING when UpdateStatus fails, got %s", failOrder.Status)
	}
	cancel()
	worker.Wait()
}
