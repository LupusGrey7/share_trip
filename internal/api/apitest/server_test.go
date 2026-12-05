package apitest

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/mock/gomock"
	"job4j.ru/share_trip/internal/observability/metrics"

	"job4j.ru/share_trip/internal/trip/usecase"

	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/requestid"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"job4j.ru/share_trip/internal/api"
	"job4j.ru/share_trip/internal/storage"

	"job4j.ru/share_trip/internal/api/apitest/fixtures"
	contracts "job4j.ru/share_trip/internal/clients/http/contract"
	"job4j.ru/share_trip/internal/clients/http/contract/mocks"

	"job4j.ru/share_trip/internal/trip/service"
)

const (
	GroupPrefixV1 = "/api/v1"
	GroupPrefixV2 = "/api/v2"
)

// var TestApp *fiber.App
var (
	testCtx       context.Context
	testDB        *sql.DB
	testPool      *pgxpool.Pool
	testApp       *fiber.App
	testContainer *postgres.PostgresContainer

	// contractClientCurrent — кого вызывает TripService в этом тесте.
	// По умолчанию allowAll (как раньше stub allowed:true). UseContractMock подменяет на MockContractClient.
	contractClientMu      sync.Mutex
	contractClientCurrent contracts.ContractClient = allowAllContract{}

	// itSerial — общий TestMain app + Keycloak/Contract stubs не изолированы между тестами.
	// Job4j CI требует t.Parallel() (paralleltest); сериализуем тело IT, чтобы stubs не гонялись.
	itSerial sync.Mutex
)

// switchingContractClient — тонкая обёртка: один раз передаём в TripService в TestMain,
// а «настоящий» клиент меняем на тест через UseContractMock (как раньше UseContractStub для httptest).
type switchingContractClient struct{}

func (switchingContractClient) CheckAvailableService(
	ctx context.Context,
	req contracts.CheckServiceRequest,
) (contracts.CheckResult, error) {
	contractClientMu.Lock()
	client := contractClientCurrent
	contractClientMu.Unlock()
	return client.CheckAvailableService(ctx, req)
}

// allowAllContract — дефолт для тестов, которым Contract не важен (create/publish).
type allowAllContract struct{}

func (allowAllContract) CheckAvailableService(
	context.Context,
	contracts.CheckServiceRequest,
) (contracts.CheckResult, error) {
	return contracts.CheckResult{Allowed: true, Reason: "ok"}, nil
}

// lockIT берёт пакетный mutex на время subtest (Unlock в Cleanup).
// Вызывать в начале каждого t.Run после t.Parallel().
func lockIT(t *testing.T) {
	t.Helper()
	itSerial.Lock()
	t.Cleanup(itSerial.Unlock)
}

// UseContractMock ставит MockContractClient (mockgen) на время теста и возвращает его для EXPECT().
func UseContractMock(t *testing.T) *mocks.MockContractClient {
	t.Helper()
	ctrl := gomock.NewController(t)
	mock := mocks.NewMockContractClient(ctrl)

	contractClientMu.Lock()
	prev := contractClientCurrent
	contractClientCurrent = mock
	contractClientMu.Unlock()

	t.Cleanup(func() {
		contractClientMu.Lock()
		contractClientCurrent = prev
		contractClientMu.Unlock()
	})
	return mock
}

/*
=== Registered Routes ===
GET /ready
GET /trip/:tripId
HEAD /ready
HEAD /trip/:tripId
POST /trip/createTripDraft
PATCH /trip/moveTripDraft-ToPublish/:tripId
*/
func TestMain(m *testing.M) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic in TestMain: %v", r)
		}
	}()
	testCtx = context.Background()

	// === 1. Start PostgreSQL container ===
	var err error

	//init BD
	dsn := initTestDb()

	waitReady(testDB)

	// Migrations
	setUpMigrations(testDB)

	testPool, err = pgxpool.New(testCtx, dsn)
	if err != nil {
		log.Fatalf("failed to create pgxpool: %v", err)
	}
	log.Println("Database and pool ready, migrations applied")

	// Initialization of dependencies (validator, services, etc.)
	validate := validator.New(validator.WithRequiredStructEnabled())

	// 1. Create a clean local registry for test, to not pollute the global
	//registry Prometheus
	registry := prometheus.NewRegistry()

	counter := prometheus.NewCounter(prometheus.CounterOpts{
		Name: "updates_skipped_total",
		Help: "Total skipped updates",
	})
	registry.MustRegister(counter)
	mu := metrics.New(registry)

	repo := storage.NewRepoPg(testPool)
	repoTrip := storage.NewTripRepository(mu, testPool)
	outboxRepo := storage.NewOutboxEventRepository(mu)

	infoUseCase := usecase.NewInfoUseCase()
	tripUseCase := usecase.NewTripUseCase()

	infoService := service.NewInfoService(infoUseCase, repo)
	// Contract: switchingContractClient → UseContractMock в StartTrip IT (лид: mock соседа, не httptest).
	tripService := service.NewTripService(mu, testPool, repoTrip, outboxRepo, tripUseCase, switchingContractClient{})

	server := api.NewServer(registry, validate, infoService, tripService) // ← add to service

	// === 2. Create Fiber application ===
	//testApp = fiber.New()
	testApp = fiber.New(fiber.Config{
		EnablePrintRoutes: true, // ← Enable automatic route output at startup
	})
	testApp.Use(requestid.New())
	testApp.Use(func(c *fiber.Ctx) error {
		log.Printf("Generated TEST_TRACE_ID: %v", c.Locals("requestid"))
		return c.Next()
	})

	// build test Server with Routes including middleware
	server.SetupRoutes(testApp, fixtures.KeycloakRefreshTokenMiddleware()) // ← add middleware Keycloak Refresh Token

	// Output all registered routes to console (explicitly)
	printRegisteredRoutes(testApp)
	log.Println("=== Test application ready ===")

	//  ===Start tests ===
	code := m.Run()

	// === 3. Correct shutdown of resources ===
	log.Println("=== Starting forced shutdown sequence ===")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	// 3.1 Fiber (give time for graceful shutdown)
	if testApp != nil {
		log.Println("Shutting down Fiber server...")
		if err := testApp.ShutdownWithContext(shutdownCtx); err != nil {
			log.Printf("Fiber shutdown error (continuing anyway): %v", err)
		} else {
			log.Println("Fiber shutdown completed")
		}
	}

	// 3.2 Close connection pools with timeout
	if testPool != nil {
		log.Println("Closing pgxpool...")
		done := make(chan struct{})
		go func() {
			testPool.Close()
			close(done)
		}()
		select {
		case <-done:
			log.Println("pgxpool closed successfully")
		case <-time.After(5 * time.Second):
			log.Println("pgxpool.Close() timed out - forcing continue")
		}
	}

	if testDB != nil {
		log.Println("Closing sql.DB...")
		_ = testDB.Close()
		log.Println("sql.DB closed")
	}

	// 3.3 Terminate Docker container with timeout
	if testContainer != nil {
		log.Println("Terminating Postgres container...")
		termCtx, termCancel := context.WithTimeout(context.Background(), 20*time.Second)
		if err := testContainer.Terminate(termCtx); err != nil {
			log.Printf("Container terminate error (continuing): %v", err)
		} else {
			log.Println("Postgres container terminated successfully")
		}
		termCancel()
	}

	// 3.4 Force exit through 2 seconds (guarantees test completion)
	log.Println("=== All cleanup done. Forcing os.Exit ===")
	time.Sleep(2 * time.Second) // даём логам вывестись
	os.Exit(code)
}

func waitReady(db *sql.DB) {
	deadline := time.Now().Add(30 * time.Second)

	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(
			context.Background(),
			2*time.Second,
		)
		err := db.PingContext(ctx)
		cancel()

		if err == nil {
			return
		}

		time.Sleep(500 * time.Millisecond)
	}

	log.Fatalf("database is not ready after timeout")
}

func printRegisteredRoutes(app *fiber.App) {
	fmt.Println("\n=== Registered Routes ===")
	routes := app.GetRoutes(true) // true = exclude middleware-only routes
	for _, route := range routes {
		fmt.Printf("%-6s %s\n", route.Method, route.Path)
	}
	fmt.Println("=========================")
}

func initTestDb() string {
	testContainer, err := postgres.Run(
		testCtx,
		"postgres:17",
		postgres.WithDatabase("testdb"),
		postgres.WithUsername("postgres"),
		postgres.WithPassword("password"),
	)
	if err != nil {
		log.Fatalf("failed to start postgres container: %v", err)
	}

	dsn, err := testContainer.ConnectionString(testCtx, "sslmode=disable")
	if err != nil {
		log.Fatalf("failed to get connection string: %v", err)
	}
	log.Println("Postgres container started")
	testDB, err = sql.Open("pgx", dsn)
	if err != nil {
		log.Fatalf("failed to open sql.DB: %v", err)
	}
	return dsn
}

func setUpMigrations(testDB *sql.DB) {
	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatalf("set goose dialect: %v", err)
	}
	if err := goose.Up(testDB, "../../../migrations"); err != nil {
		log.Fatalf("run migrations: %v", err)
	}
}
