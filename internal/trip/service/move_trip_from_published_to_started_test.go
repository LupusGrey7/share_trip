package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	contracts "job4j.ru/share_trip/internal/clients/http/contract"
	"job4j.ru/share_trip/internal/clients/http/contract/mocks"
	"job4j.ru/share_trip/internal/trip/domain"
	"job4j.ru/share_trip/internal/trip/usecase"
)

const (
	testCompanyID    = "company-123"
	testServiceCode  = "trip_start"
	selectTripStatus = `
		SELECT ts.name
		FROM trips t
		JOIN trip_status ts ON ts.id = t.trip_status_id
		WHERE t.id = $1
`
)

func startTripContractRequest() contracts.CheckServiceRequest {
	return contracts.CheckServiceRequest{
		CompanyID:   testCompanyID,
		ServiceCode: testServiceCode,
	}
}

// mustSeedPublishedTrip prepares a trip in Postgres with a status of 'published'
// (create draft → publish; outbox writing real).
func mustSeedPublishedTrip(t *testing.T, driverID uuid.UUID) string {
	t.Helper()
	svc := newTripService(allowAllContract{})

	created, err := svc.CreateTripDraft(context.Background(), domain.CreateTripInput{
		DriverID:       driverID,
		FromPoint:      "A",
		ToPoint:        "B",
		DepartureTime:  time.Now().UTC().Add(24 * time.Hour),
		AvailableSeats: 2,
	})
	require.NoError(t, err)

	published, err := svc.MoveTripFromDraftToPublish(context.Background(), domain.MoveTripFromDraftToPublishInput{
		ID:        created.ID.String(),
		CompanyID: testCompanyID,
		ClientID:  driverID,
	})
	require.NoError(t, err)
	require.Equal(t, domain.StatusPublished, published.Status)
	return published.ID.String()
}

func tripStatusName(t *testing.T, tripID string) string {
	t.Helper()
	var name string
	err := testDB.QueryRowContext(testCtx, selectTripStatus, tripID).Scan(&name)
	require.NoError(t, err)
	return name
}

// Scenario: Contract allows the service (allowed=true).
// Expect:   no error (HTTP 200); trip status in DB = started; response Allowed=true.
func TestTripService_MoveTripFromPublishedToStarted_Allowed(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	contract := mocks.NewMockContractClient(ctrl)
	contract.EXPECT().
		CheckAvailableService(gomock.Any(), startTripContractRequest()).
		Return(contracts.CheckResult{Allowed: true, Reason: "service_allowed"}, nil)

	driverID := uuid.New()
	tripID := mustSeedPublishedTrip(t, driverID)
	svc := newTripService(contract)

	res, err := svc.MoveTripFromPublishedToStarted(context.Background(), domain.MoveTripFromPublishedToStartedInput{
		ID:          tripID,
		ClientID:    driverID,
		CompanyID:   testCompanyID,
		ServiceCode: domain.ServiceCodeTripStart,
	})

	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, domain.StatusStarted, res.Status)
	assert.True(t, res.Allowed)
	assert.Equal(t, "service_allowed", res.Reason)
	assert.Equal(t, "started", tripStatusName(t, tripID))
}

// Scenario: Contract denies the service (allowed=false).
// Expect:   usecase.ErrConflict (HTTP 409); trip is not updated; status in DB stays published.
func TestTripService_MoveTripFromPublishedToStarted_Denied(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	contract := mocks.NewMockContractClient(ctrl)
	contract.EXPECT().
		CheckAvailableService(gomock.Any(), startTripContractRequest()).
		Return(contracts.CheckResult{Allowed: false, Reason: "service_not_allowed"}, nil)

	driverID := uuid.New()
	tripID := mustSeedPublishedTrip(t, driverID)
	svc := newTripService(contract)

	res, err := svc.MoveTripFromPublishedToStarted(context.Background(), domain.MoveTripFromPublishedToStartedInput{
		ID:          tripID,
		ClientID:    driverID,
		CompanyID:   testCompanyID,
		ServiceCode: domain.ServiceCodeTripStart,
	})

	require.ErrorIs(t, err, usecase.ErrConflict)
	assert.Nil(t, res)
	assert.Equal(t, "published", tripStatusName(t, tripID))
}

// Scenario: Contract does not answer in time.
// Expect:   contracts.ErrTimeout (HTTP 504); trip is not updated; status in DB stays published.
func TestTripService_MoveTripFromPublishedToStarted_Timeout(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	contract := mocks.NewMockContractClient(ctrl)
	contract.EXPECT().
		CheckAvailableService(gomock.Any(), startTripContractRequest()).
		Return(contracts.CheckResult{}, contracts.ErrTimeout)

	driverID := uuid.New()
	tripID := mustSeedPublishedTrip(t, driverID)
	svc := newTripService(contract)

	res, err := svc.MoveTripFromPublishedToStarted(context.Background(), domain.MoveTripFromPublishedToStartedInput{
		ID:          tripID,
		ClientID:    driverID,
		CompanyID:   testCompanyID,
		ServiceCode: domain.ServiceCodeTripStart,
	})

	require.ErrorIs(t, err, contracts.ErrTimeout)
	assert.Nil(t, res)
	assert.Equal(t, "published", tripStatusName(t, tripID))
}

// Scenario: Contract is down (5xx after retries).
// Expect:   contracts.ErrUnavailable (HTTP 503); trip is not updated; status in DB stays published.
func TestTripService_MoveTripFromPublishedToStarted_Unavailable(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	contract := mocks.NewMockContractClient(ctrl)
	contract.EXPECT().
		CheckAvailableService(gomock.Any(), startTripContractRequest()).
		Return(contracts.CheckResult{}, contracts.ErrUnavailable)

	driverID := uuid.New()
	tripID := mustSeedPublishedTrip(t, driverID)
	svc := newTripService(contract)

	res, err := svc.MoveTripFromPublishedToStarted(context.Background(), domain.MoveTripFromPublishedToStartedInput{
		ID:          tripID,
		ClientID:    driverID,
		CompanyID:   testCompanyID,
		ServiceCode: domain.ServiceCodeTripStart,
	})

	require.ErrorIs(t, err, contracts.ErrUnavailable)
	assert.Nil(t, res)
	assert.Equal(t, "published", tripStatusName(t, tripID))
}
