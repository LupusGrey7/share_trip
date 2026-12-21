package service_test

import (
	"context"
	"database/sql"
	"log"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	contracts "job4j.ru/share_trip/internal/clients/http/contract"
	"job4j.ru/share_trip/internal/observability/metrics"
	"job4j.ru/share_trip/internal/storage"
	"job4j.ru/share_trip/internal/trip/service"
	"job4j.ru/share_trip/internal/trip/usecase"
)

// Stand for package service_test: one Postgres (testcontainers) for all tests in the package.
// Neighbor Contract — always mockgen-mock in the tests;
//
//	DB — real in the test container.
var (
	testCtx       context.Context
	testDB        *sql.DB
	testPool      *pgxpool.Pool
	testContainer *postgres.PostgresContainer
	testMetrics   *metrics.Metrics
	testTripRepo  storage.BaseTxTripRepository
	testOutbox    storage.OutboxRepository
)

// allowAllContract — only to seed draft→published without mock for each seed.
type allowAllContract struct{}

func (allowAllContract) CheckAvailableService(
	context.Context,
	contracts.CheckServiceRequest,
) (contracts.CheckResult, error) {
	return contracts.CheckResult{Allowed: true, Reason: "ok"}, nil
}

func TestMain(m *testing.M) {
	testCtx = context.Background()

	var err error
	testContainer, err = postgres.Run(
		testCtx,
		"postgres:17",
		postgres.WithDatabase("testdb"),
		postgres.WithUsername("postgres"),
		postgres.WithPassword("password"),
	)
	if err != nil {
		log.Fatalf("postgres container: %v", err)
	}

	dsn, err := testContainer.ConnectionString(testCtx, "sslmode=disable")
	if err != nil {
		log.Fatalf("connection string: %v", err)
	}

	testDB, err = sql.Open("pgx", dsn)
	if err != nil {
		log.Fatalf("sql.Open: %v", err)
	}
	waitReady(testDB)

	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatalf("goose dialect: %v", err)
	}
	if err := goose.Up(testDB, "../../../migrations"); err != nil {
		log.Fatalf("goose up: %v", err)
	}

	testPool, err = pgxpool.New(testCtx, dsn)
	if err != nil {
		log.Fatalf("pgxpool: %v", err)
	}

	registry := prometheus.NewRegistry()
	testMetrics = metrics.New(registry)
	testTripRepo = storage.NewTripRepository(testMetrics, testPool)
	testOutbox = storage.NewOutboxEventRepository(testMetrics)

	code := m.Run()

	testPool.Close()
	_ = testDB.Close()
	termCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	_ = testContainer.Terminate(termCtx)
	cancel()
	os.Exit(code)
}

func waitReady(db *sql.DB) {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := db.PingContext(ctx)
		cancel()
		if err == nil {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	log.Fatalf("database is not ready")
}

func newTripService(contract contracts.ContractClient) *service.TripService {
	return service.NewTripService(
		testMetrics,
		testPool,
		testTripRepo,
		testOutbox,
		usecase.NewTripUseCase(),
		contract,
	)
}
