package apitest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"job4j.ru/share_trip/internal/api"
	"job4j.ru/share_trip/internal/api/apitest/fixtures"
	contracts "job4j.ru/share_trip/internal/clients/http/contract"
)

const (
	testCompanyIDForStart         = "acme01"
	testServiceCode               = "trip_start"
	moveTripPublishedToStartedURL = GroupPrefixV2 +
		"/trip/moveTripPublished-ToStarted/%s/company/%s/service/%s"
	selectTripStatusName = `
		SELECT ts.name
		FROM trips t
		JOIN trip_status ts ON ts.id = t.trip_status_id
		WHERE t.id = $1
`
)

func startTripContractRequest() contracts.CheckServiceRequest {
	return contracts.CheckServiceRequest{
		CompanyID:   testCompanyIDForStart,
		ServiceCode: testServiceCode,
	}
}

func TestServer_MoveTripFromPublishedToStarted(t *testing.T) {
	t.Parallel()

	// http 200
	t.Run("success_when_contract_allows", func(t *testing.T) {
		t.Parallel()
		lockIT(t)
		fixtures.UseStubClientID(t, fixtures.NormalClientID)
		mock := UseContractMock(t)
		mock.EXPECT().
			CheckAvailableService(gomock.Any(), startTripContractRequest()).
			Return(contracts.CheckResult{Allowed: true, Reason: "ok"}, nil)

		tripID := mustCreatePublishedTrip(t)

		resp := mustStartTrip(t, tripID)
		defer closeResponseBody(t, resp)

		require.Equal(t, http.StatusOK, resp.StatusCode)

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		var got api.MoveTripFromPublishedToStartedResponse
		require.NoError(t, json.Unmarshal(body, &got))
		require.Equal(t, api.StatusEnum("started"), got.Status)
		require.True(t, got.Allowed)

		require.Equal(t, "started", tripStatusName(t, tripID))
	})

	// 204 — Contract вызывается до tx и на повторном старте (см. service)
	t.Run("no_content_when_trip_already_started", func(t *testing.T) {
		t.Parallel()
		lockIT(t)
		fixtures.UseStubClientID(t, fixtures.NormalClientID)
		mock := UseContractMock(t)
		mock.EXPECT().
			CheckAvailableService(gomock.Any(), startTripContractRequest()).
			Return(contracts.CheckResult{Allowed: true, Reason: "ok"}, nil).
			Times(2)

		tripID := mustCreatePublishedTrip(t)

		first := mustStartTrip(t, tripID)
		require.Equal(t, http.StatusOK, first.StatusCode)
		closeResponseBody(t, first)

		second := mustStartTrip(t, tripID)
		defer closeResponseBody(t, second)

		require.Equal(t, http.StatusNoContent, second.StatusCode)
		require.Equal(t, "started", tripStatusName(t, tripID))
	})

	// http 401 — handler не доходит до Contract
	t.Run("unauthorized_without_claims", func(t *testing.T) {
		t.Parallel()
		lockIT(t)
		fixtures.UseStubClientID(t, fixtures.NormalClientID)
		tripID := mustCreatePublishedTrip(t)

		fixtures.UseStubNoClaims(t)
		resp := mustStartTrip(t, tripID)
		defer closeResponseBody(t, resp)

		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})

	// http 403 — Contract всё равно вызывается первым в service
	t.Run("forbidden_when_caller_is_not_driver", func(t *testing.T) {
		t.Parallel()
		lockIT(t)
		fixtures.UseStubClientID(t, fixtures.NormalClientID)
		mock := UseContractMock(t)
		mock.EXPECT().
			CheckAvailableService(gomock.Any(), startTripContractRequest()).
			Return(contracts.CheckResult{Allowed: true, Reason: "ok"}, nil)

		tripID := mustCreatePublishedTrip(t)

		fixtures.UseStubClientID(t, fixtures.InvalidClientID)
		resp := mustStartTrip(t, tripID)
		defer closeResponseBody(t, resp)

		require.Equal(t, http.StatusForbidden, resp.StatusCode)
		require.Equal(t, "published", tripStatusName(t, tripID))
	})

	// http 409 — company not found мапится клиентом в Allowed=false (не fail-closed)
	t.Run("conflict_when_contract_company_not_found", func(t *testing.T) {
		t.Parallel()
		lockIT(t)
		fixtures.UseStubClientID(t, fixtures.NormalClientID)
		mock := UseContractMock(t)
		mock.EXPECT().
			CheckAvailableService(gomock.Any(), startTripContractRequest()).
			Return(contracts.CheckResult{Allowed: false, Reason: "company not found"}, nil)

		tripID := mustCreatePublishedTrip(t)

		resp := mustStartTrip(t, tripID)
		defer closeResponseBody(t, resp)

		require.Equal(t, http.StatusConflict, resp.StatusCode)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		var apiResp api.Response
		require.NoError(t, json.Unmarshal(body, &apiResp))
		require.Contains(t, strings.ToLower(apiResp.Message), "company not found")
		require.Equal(t, "published", tripStatusName(t, tripID))
	})

	// http 409
	t.Run("conflict_when_contract_denies_status_unchanged", func(t *testing.T) {
		t.Parallel()
		lockIT(t)
		fixtures.UseStubClientID(t, fixtures.NormalClientID)
		mock := UseContractMock(t)
		mock.EXPECT().
			CheckAvailableService(gomock.Any(), startTripContractRequest()).
			Return(contracts.CheckResult{Allowed: false, Reason: "quota"}, nil)

		tripID := mustCreatePublishedTrip(t)

		resp := mustStartTrip(t, tripID)
		defer closeResponseBody(t, resp)

		require.Equal(t, http.StatusConflict, resp.StatusCode)
		require.Equal(t, "published", tripStatusName(t, tripID))
	})

	// http 504
	t.Run("gateway_timeout_when_contract_times_out_status_unchanged", func(t *testing.T) {
		t.Parallel()
		lockIT(t)
		fixtures.UseStubClientID(t, fixtures.NormalClientID)
		mock := UseContractMock(t)
		mock.EXPECT().
			CheckAvailableService(gomock.Any(), startTripContractRequest()).
			Return(contracts.CheckResult{}, contracts.ErrTimeout)

		tripID := mustCreatePublishedTrip(t)

		resp := mustStartTrip(t, tripID)
		defer closeResponseBody(t, resp)

		require.Equal(t, http.StatusGatewayTimeout, resp.StatusCode)

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		var apiResp api.Response
		require.NoError(t, json.Unmarshal(body, &apiResp))
		require.Equal(t, api.ErrorContractTimeout, apiResp.Message)
		require.Equal(t, "published", tripStatusName(t, tripID))
	})

	// http 503
	t.Run("unavailable_when_contract_503_status_unchanged", func(t *testing.T) {
		t.Parallel()
		lockIT(t)
		fixtures.UseStubClientID(t, fixtures.NormalClientID)
		mock := UseContractMock(t)
		mock.EXPECT().
			CheckAvailableService(gomock.Any(), startTripContractRequest()).
			Return(contracts.CheckResult{}, contracts.ErrUnavailable)

		tripID := mustCreatePublishedTrip(t)

		resp := mustStartTrip(t, tripID)
		defer closeResponseBody(t, resp)

		require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		var apiResp api.Response
		require.NoError(t, json.Unmarshal(body, &apiResp))
		require.Equal(t, api.ErrorContractUnavailable, apiResp.Message)
		require.Equal(t, "published", tripStatusName(t, tripID))
	})
}

func mustCreatePublishedTrip(t *testing.T) string {
	t.Helper()
	created := mustCreateTripDraft(t, createTripDraftRequestModel())
	resp := mustPublishTripDraft(t, created.ID.String())
	defer closeResponseBody(t, resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	return created.ID.String()
}

func closeResponseBody(t *testing.T, resp *http.Response) {
	t.Helper()
	if err := resp.Body.Close(); err != nil {
		t.Logf("failed to close body: %v", err)
	}
}

func mustStartTrip(t *testing.T, tripID string) *http.Response {
	t.Helper()
	url := fmt.Sprintf(moveTripPublishedToStartedURL, tripID, testCompanyIDForStart, testServiceCode)
	req, err := http.NewRequest(http.MethodPatch, url, nil)
	require.NoError(t, err)
	req.Header.Set(fixtures.RefreshTokenHeader, fixtures.RefreshTokenValue)

	resp, err := testApp.Test(req, -1)
	require.NoError(t, err)
	return resp
}

func tripStatusName(t *testing.T, tripID string) string {
	t.Helper()
	var name string
	err := testDB.QueryRowContext(testCtx, selectTripStatusName, tripID).Scan(&name)
	require.NoError(t, err)
	return name
}
