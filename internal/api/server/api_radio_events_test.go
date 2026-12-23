// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ellanetworks/core/internal/dbwriter"
)

type RadioEvent struct {
	ID           int    `json:"id"`
	Timestamp    string `json:"timestamp"`
	Protocol     string `json:"protocol"`
	MessageType  string `json:"message_type"`
	Direction    string `json:"direction"`
	Radio        string `json:"radio"`
	RadioRef     string `json:"radio_ref"`
	Address      string `json:"address"`
	Details      string `json:"details"`
	SubscriberID string `json:"subscriber_id"`
}

type ListRadioEventResponseResult struct {
	Items      []RadioEvent `json:"items"`
	Page       int          `json:"page"`
	PerPage    int          `json:"per_page"`
	TotalCount int          `json:"total_count"`
}

type ListRadioEventResponse struct {
	Result ListRadioEventResponseResult `json:"result"`
	Error  string                       `json:"error,omitempty"`
}

type GetRadioEventsRetentionPolicyResponseResult struct {
	Days int `json:"days"`
}

type UpdateRadioEventPolicyResponseResult struct {
	Message string `json:"message"`
}

func listRadioEvents(url string, client *http.Client, token string, page int, perPage int, filters map[string]string) (int, *ListRadioEventResponse, error) {
	var queryParams []string

	queryParams = append(queryParams, fmt.Sprintf("page=%d", page))
	queryParams = append(queryParams, fmt.Sprintf("per_page=%d", perPage))

	for k, v := range filters {
		queryParams = append(queryParams, fmt.Sprintf("%s=%s", k, v))
	}

	return apiDo[ListRadioEventResponse](client, "GET", fmt.Sprintf("%s/api/v1/ran/events?%s", url, strings.Join(queryParams, "&")), token, nil)
}

func getRadioEvent(url string, client *http.Client, token string, id int) (int, *http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), "GET", fmt.Sprintf("%s/api/v1/ran/events/%d", url, id), nil)
	if err != nil {
		return 0, nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)

	res, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}

	return res.StatusCode, res, nil
}

func clearRadioEvents(url string, client *http.Client, token string) (int, error) {
	req, err := http.NewRequestWithContext(context.Background(), "DELETE", url+"/api/v1/ran/events", nil)
	if err != nil {
		return 0, err
	}

	req.Header.Set("Authorization", "Bearer "+token)

	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}

	defer func() {
		if err := res.Body.Close(); err != nil {
			panic(err)
		}
	}()

	return res.StatusCode, nil
}

func TestAPIRadioEvents(t *testing.T) {
	env, client, token := newAuthedTestEnv(t)

	statusCode, response, err := listRadioEvents(env.Server.URL, client, token, 1, 10, nil)
	if err != nil {
		t.Fatalf("couldn't list radio events: %s", err)
	}

	if statusCode != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, statusCode)
	}

	if len(response.Result.Items) != 0 {
		t.Fatalf("expected 0 networks log, got %d", len(response.Result.Items))
	}

	if response.Result.Page != 1 {
		t.Fatalf("expected page to be 1, got %d", response.Result.Page)
	}

	if response.Result.PerPage != 10 {
		t.Fatalf("expected per_page to be 10, got %d", response.Result.PerPage)
	}

	if response.Result.TotalCount != 0 {
		t.Fatalf("expected total_count to be 0, got %d", response.Result.TotalCount)
	}

	if response.Error != "" {
		t.Fatalf("unexpected error :%q", response.Error)
	}
}

func TestListRadioEventsWithFilter(t *testing.T) {
	tempDir := t.TempDir()

	dbPath := filepath.Join(tempDir, "db.sqlite3")

	env, err := setupServer(dbPath)
	if err != nil {
		t.Fatalf("couldn't create test server: %s", err)
	}
	defer env.Server.Close()

	client := newTestClient(env.Server)

	token, err := initializeAndRefresh(env.Server.URL, client)
	if err != nil {
		t.Fatalf("couldn't create first user and login: %s", err)
	}

	err = env.DB.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
		Timestamp:   tsMillis("2024-10-01T10:00:00Z"),
		Protocol:    "NGAP",
		MessageType: "test_event",
		Direction:   "inbound",
		Details:     "Whatever 1",
		Raw:         []byte("SGVsbG8gd29ybGQh"),
	})
	if err != nil {
		t.Fatalf("couldn't insert radio event: %s", err)
	}

	err = env.DB.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
		Timestamp:   tsMillis("2024-10-01T11:00:00Z"),
		Protocol:    "NGAP",
		MessageType: "another_event",
		Direction:   "outbound",
		Details:     "Whatever 2",
		Raw:         []byte("SGVsbG8gd29ybGQh"),
	})
	if err != nil {
		t.Fatalf("couldn't insert radio event: %s", err)
	}

	err = env.DB.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
		Timestamp:   tsMillis("2024-10-01T12:00:00Z"),
		Protocol:    "NAS",
		MessageType: "test_event",
		Direction:   "inbound",
		Details:     "Whatever 3",
		Raw:         []byte("SGVsbG8gd29ybGQh"),
	})
	if err != nil {
		t.Fatalf("couldn't insert radio event: %s", err)
	}

	filters := map[string]string{
		"protocol": "NAS",
	}

	statusCode, response, err := listRadioEvents(env.Server.URL, client, token, 1, 10, filters)
	if err != nil {
		t.Fatalf("couldn't list radio events: %s", err)
	}

	if statusCode != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, statusCode)
	}

	if len(response.Result.Items) != 1 {
		t.Fatalf("expected 1 radio event, got %d", len(response.Result.Items))
	}
}

func TestGetRadioEvent(t *testing.T) {
	env, client, token := newAuthedTestEnv(t)

	// Insert a test event
	err := env.DB.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
		Timestamp:   tsMillis("2024-10-01T10:00:00Z"),
		Protocol:    "NGAP",
		MessageType: "test_event",
		Direction:   "inbound",
		Details:     "Test event",
		Raw:         []byte("test_raw_data"),
	})
	if err != nil {
		t.Fatalf("couldn't insert radio event: %s", err)
	}

	t.Run("Success - get radio event by ID", func(t *testing.T) {
		statusCode, res, err := getRadioEvent(env.Server.URL, client, token, 1)
		if err != nil {
			t.Fatalf("couldn't get radio event: %s", err)
		}

		defer func() {
			_ = res.Body.Close()
		}()

		if statusCode != http.StatusOK {
			t.Fatalf("expected status %d, got %d", http.StatusOK, statusCode)
		}

		var response map[string]interface{}
		if err := json.NewDecoder(res.Body).Decode(&response); err != nil {
			t.Fatalf("couldn't decode response: %s", err)
		}

		result, ok := response["result"].(map[string]interface{})
		if !ok {
			t.Fatalf("expected result in response")
		}

		if result["raw"] == nil {
			t.Fatalf("expected raw data in response")
		}
	})

	t.Run("Invalid ID - non-numeric", func(t *testing.T) {
		req, _ := http.NewRequestWithContext(context.Background(), "GET", env.Server.URL+"/api/v1/ran/events/invalid", nil)
		req.Header.Set("Authorization", "Bearer "+token)

		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("couldn't do request: %s", err)
		}

		defer func() {
			_ = res.Body.Close()
		}()

		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected status %d, got %d", http.StatusBadRequest, res.StatusCode)
		}
	})

	t.Run("Invalid ID - zero", func(t *testing.T) {
		statusCode, res, err := getRadioEvent(env.Server.URL, client, token, 0)
		if err != nil {
			t.Fatalf("couldn't get radio event: %s", err)
		}

		defer func() {
			_ = res.Body.Close()
		}()

		if statusCode != http.StatusBadRequest {
			t.Fatalf("expected status %d, got %d", http.StatusBadRequest, statusCode)
		}
	})

	t.Run("Invalid ID - negative", func(t *testing.T) {
		statusCode, res, err := getRadioEvent(env.Server.URL, client, token, -1)
		if err != nil {
			t.Fatalf("couldn't get radio event: %s", err)
		}

		defer func() {
			_ = res.Body.Close()
		}()

		if statusCode != http.StatusBadRequest {
			t.Fatalf("expected status %d, got %d", http.StatusBadRequest, statusCode)
		}
	})
}

func TestClearRadioEvents(t *testing.T) {
	env, client, token := newAuthedTestEnv(t)

	// Insert test events
	for i := 0; i < 5; i++ {
		err := env.DB.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
			Timestamp:   tsMillis(fmt.Sprintf("2024-10-01T%02d:00:00Z", 10+i)),
			Protocol:    "NGAP",
			MessageType: "test_event",
			Direction:   "inbound",
			Details:     fmt.Sprintf("Test event %d", i+1),
			Raw:         []byte("test_raw_data"),
		})
		if err != nil {
			t.Fatalf("couldn't insert radio event: %s", err)
		}
	}

	// Verify events exist
	statusCode, response, err := listRadioEvents(env.Server.URL, client, token, 1, 10, nil)
	if err != nil {
		t.Fatalf("couldn't list radio events: %s", err)
	}

	if statusCode != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, statusCode)
	}

	if len(response.Result.Items) != 5 {
		t.Fatalf("expected 5 radio events before clear, got %d", len(response.Result.Items))
	}

	t.Run("Success - clear all radio events", func(t *testing.T) {
		statusCode, err := clearRadioEvents(env.Server.URL, client, token)
		if err != nil {
			t.Fatalf("couldn't clear radio events: %s", err)
		}

		if statusCode != http.StatusOK {
			t.Fatalf("expected status %d, got %d", http.StatusOK, statusCode)
		}

		// Verify events are cleared
		statusCode, response, err := listRadioEvents(env.Server.URL, client, token, 1, 10, nil)
		if err != nil {
			t.Fatalf("couldn't list radio events: %s", err)
		}

		if statusCode != http.StatusOK {
			t.Fatalf("expected status %d, got %d", http.StatusOK, statusCode)
		}

		if len(response.Result.Items) != 0 {
			t.Fatalf("expected 0 radio events after clear, got %d", len(response.Result.Items))
		}

		if response.Result.TotalCount != 0 {
			t.Fatalf("expected total_count 0 after clear, got %d", response.Result.TotalCount)
		}
	})
}

func TestListRadioEventsFilters(t *testing.T) {
	env, client, token := newAuthedTestEnv(t)

	// Insert various test events
	events := []dbwriter.RadioEvent{
		{
			Timestamp:     tsMillis("2024-10-01T10:00:00Z"),
			Protocol:      "NGAP",
			MessageType:   "InitialUEMessage",
			Direction:     "inbound",
			LocalAddress:  "192.168.1.1:38412",
			RemoteAddress: "192.168.1.100:12345",
			RadioName:     "gnb-alpha",
			RadioRef:      "gNB:001-01:00000a@24",
			Details:       "Event 1",
			Raw:           []byte("data1"),
			IMSI:          "001010000000001",
		},
		{
			Timestamp:     tsMillis("2024-10-01T11:00:00Z"),
			Protocol:      "NGAP",
			MessageType:   "UplinkNASTransport",
			Direction:     "outbound",
			LocalAddress:  "192.168.1.1:38412",
			RemoteAddress: "192.168.1.101:12346",
			RadioName:     "gnb-alpha",
			RadioRef:      "gNB:001-01:00000a@24",
			Details:       "Event 2",
			Raw:           []byte("data2"),
			IMSI:          "001010000000001",
		},
		{
			Timestamp:     tsMillis("2024-10-01T12:00:00Z"),
			Protocol:      "NAS",
			MessageType:   "RegistrationRequest",
			Direction:     "inbound",
			LocalAddress:  "192.168.1.1:38412",
			RemoteAddress: "192.168.1.102:12347",
			RadioName:     "gnb-beta",
			RadioRef:      "gNB:001-01:00000b@24",
			Details:       "Event 3",
			Raw:           []byte("data3"),
		},
		{
			Timestamp:     tsMillis("2024-10-01T13:00:00Z"),
			Protocol:      "NGAP",
			MessageType:   "InitialUEMessage",
			Direction:     "inbound",
			LocalAddress:  "192.168.1.2:38412",
			RemoteAddress: "192.168.1.103:12348",
			RadioName:     "gnb-beta",
			RadioRef:      "gNB:001-01:00000b@24",
			Details:       "Event 4",
			Raw:           []byte("data4"),
			IMSI:          "001010000000002",
		},
	}

	for _, event := range events {
		err := env.DB.InsertRadioEvent(context.Background(), &event)
		if err != nil {
			t.Fatalf("couldn't insert radio event: %s", err)
		}
	}

	tests := []struct {
		name           string
		filters        map[string]string
		expectedCount  int
		expectedStatus int
		expectedError  string
	}{
		{
			name:           "Filter by direction - inbound",
			filters:        map[string]string{"direction": "inbound"},
			expectedCount:  3,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "Filter by direction - outbound",
			filters:        map[string]string{"direction": "outbound"},
			expectedCount:  1,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "Filter by message_type",
			filters:        map[string]string{"message_type": "InitialUEMessage"},
			expectedCount:  2,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "Filter by radio ref",
			filters:        map[string]string{"radio": "gNB:001-01:00000b@24"},
			expectedCount:  2,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "Filter by radio ref of a radio without events",
			filters:        map[string]string{"radio": "gNB:001-01:00000c@24"},
			expectedCount:  0,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "Filter by radio name is rejected",
			filters:        map[string]string{"radio": "gnb-beta"},
			expectedStatus: http.StatusBadRequest,
			expectedError:  `invalid radio: radio "gnb-beta" is not <type>:<plmn>:<id>`,
		},
		{
			name:           "Filter by start",
			filters:        map[string]string{"start": "2024-10-01T11:30:00Z"},
			expectedCount:  2,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "Filter by end",
			filters:        map[string]string{"end": "2024-10-01T11:30:00Z"},
			expectedCount:  2,
			expectedStatus: http.StatusOK,
		},
		{
			name: "Filter by timestamp range",
			filters: map[string]string{
				"start": "2024-10-01T10:30:00Z",
				"end":   "2024-10-01T12:30:00Z",
			},
			expectedCount:  2,
			expectedStatus: http.StatusOK,
		},
		{
			name: "Multiple filters",
			filters: map[string]string{
				"protocol":  "NGAP",
				"direction": "inbound",
			},
			expectedCount:  2,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "Filter by subscriber",
			filters:        map[string]string{"subscriber_id": "001010000000001"},
			expectedCount:  2,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "Filter by subscriber and message_type",
			filters:        map[string]string{"subscriber_id": "001010000000002", "message_type": "InitialUEMessage"},
			expectedCount:  1,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "Filter by subscriber without events",
			filters:        map[string]string{"subscriber_id": "001010000000003"},
			expectedCount:  0,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "Invalid subscriber_id",
			filters:        map[string]string{"subscriber_id": "imsi-001010000000001"},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "invalid subscriber_id: invalid IMSI length: 20 (must be 6 to 15 digits)",
		},
		{
			name:           "Invalid direction",
			filters:        map[string]string{"direction": "invalid"},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "invalid direction",
		},
		{
			name:           "Invalid start format",
			filters:        map[string]string{"start": "not-a-timestamp"},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "invalid start timestamp: must be RFC3339, e.g. 2006-01-02T15:04:05Z",
		},
		{
			name:           "Invalid end format",
			filters:        map[string]string{"end": "2024-10-01"},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "invalid end timestamp: must be RFC3339, e.g. 2006-01-02T15:04:05Z",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statusCode, response, err := listRadioEvents(env.Server.URL, client, token, 1, 10, tt.filters)
			if err != nil {
				t.Fatalf("couldn't list radio events: %s", err)
			}

			if statusCode != tt.expectedStatus {
				t.Fatalf("expected status %d, got %d", tt.expectedStatus, statusCode)
			}

			if tt.expectedStatus == http.StatusOK {
				if len(response.Result.Items) != tt.expectedCount {
					t.Fatalf("expected %d radio events, got %d", tt.expectedCount, len(response.Result.Items))
				}

				if want, ok := tt.filters["subscriber_id"]; ok {
					for _, item := range response.Result.Items {
						if item.SubscriberID != want {
							t.Fatalf("event %d has subscriber_id %q, want %q", item.ID, item.SubscriberID, want)
						}
					}
				}
			} else {
				if response.Error != tt.expectedError {
					t.Fatalf("expected error %q, got %q", tt.expectedError, response.Error)
				}
			}
		})
	}
}

func TestListRadioEventsPagination(t *testing.T) {
	env, client, token := newAuthedTestEnv(t)

	// Insert 15 test events
	base := tsMillis("2024-10-01T10:00:00Z")

	for i := 0; i < 15; i++ {
		err := env.DB.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
			Timestamp:   base + int64(i)*3_600_000,
			Protocol:    "NGAP",
			MessageType: fmt.Sprintf("event_%d", i+1),
			Direction:   "inbound",
			Details:     fmt.Sprintf("Event %d", i+1),
			Raw:         []byte(fmt.Sprintf("data%d", i+1)),
		})
		if err != nil {
			t.Fatalf("couldn't insert radio event: %s", err)
		}
	}

	t.Run("Invalid page - less than 1", func(t *testing.T) {
		statusCode, response, err := listRadioEvents(env.Server.URL, client, token, 0, 10, nil)
		if err != nil {
			t.Fatalf("couldn't list radio events: %s", err)
		}

		if statusCode != http.StatusBadRequest {
			t.Fatalf("expected status %d, got %d", http.StatusBadRequest, statusCode)
		}

		if response.Error != "page must be >= 1" {
			t.Fatalf("expected error 'page must be >= 1', got %q", response.Error)
		}
	})

	t.Run("Invalid per_page - less than 1", func(t *testing.T) {
		statusCode, response, err := listRadioEvents(env.Server.URL, client, token, 1, 0, nil)
		if err != nil {
			t.Fatalf("couldn't list radio events: %s", err)
		}

		if statusCode != http.StatusBadRequest {
			t.Fatalf("expected status %d, got %d", http.StatusBadRequest, statusCode)
		}

		if response.Error != "per_page must be between 1 and 100" {
			t.Fatalf("expected error 'per_page must be between 1 and 100', got %q", response.Error)
		}
	})

	t.Run("Invalid per_page - greater than 100", func(t *testing.T) {
		statusCode, response, err := listRadioEvents(env.Server.URL, client, token, 1, 101, nil)
		if err != nil {
			t.Fatalf("couldn't list radio events: %s", err)
		}

		if statusCode != http.StatusBadRequest {
			t.Fatalf("expected status %d, got %d", http.StatusBadRequest, statusCode)
		}

		if response.Error != "per_page must be between 1 and 100" {
			t.Fatalf("expected error 'per_page must be between 1 and 100', got %q", response.Error)
		}
	})

	t.Run("Page 1 with 10 per page", func(t *testing.T) {
		statusCode, response, err := listRadioEvents(env.Server.URL, client, token, 1, 10, nil)
		if err != nil {
			t.Fatalf("couldn't list radio events: %s", err)
		}

		if statusCode != http.StatusOK {
			t.Fatalf("expected status %d, got %d", http.StatusOK, statusCode)
		}

		if len(response.Result.Items) != 10 {
			t.Fatalf("expected 10 radio events, got %d", len(response.Result.Items))
		}

		if response.Result.TotalCount != 15 {
			t.Fatalf("expected total_count 15, got %d", response.Result.TotalCount)
		}
	})

	t.Run("Page 2 with 10 per page", func(t *testing.T) {
		statusCode, response, err := listRadioEvents(env.Server.URL, client, token, 2, 10, nil)
		if err != nil {
			t.Fatalf("couldn't list radio events: %s", err)
		}

		if statusCode != http.StatusOK {
			t.Fatalf("expected status %d, got %d", http.StatusOK, statusCode)
		}

		if len(response.Result.Items) != 5 {
			t.Fatalf("expected 5 radio events on page 2, got %d", len(response.Result.Items))
		}

		if response.Result.TotalCount != 15 {
			t.Fatalf("expected total_count 15, got %d", response.Result.TotalCount)
		}
	})
}

func TestRadioEventDetailsRequireNetworkManager(t *testing.T) {
	env, client, token := newAuthedTestEnv(t)

	raw := []byte("radio_event_raw_bytes")

	err := env.DB.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
		Timestamp:   tsMillis("2024-10-01T10:00:00Z"),
		Protocol:    "NGAP",
		MessageType: "test_event",
		Direction:   "inbound",
		Raw:         raw,
	})
	if err != nil {
		t.Fatalf("couldn't insert radio event: %s", err)
	}

	roClient := newTestClient(env.Server)

	roToken, err := createUserAndLogin(env.Server.URL, token, "events-ro@ellanetworks.com", RoleReadOnly, roClient)
	if err != nil {
		t.Fatalf("create read-only user: %s", err)
	}

	nmClient := newTestClient(env.Server)

	nmToken, err := createUserAndLogin(env.Server.URL, token, "events-nm@ellanetworks.com", RoleNetworkManager, nmClient)
	if err != nil {
		t.Fatalf("create network manager user: %s", err)
	}

	status, list, err := apiDo[map[string]any](roClient, "GET", env.Server.URL+"/api/v1/ran/events?page=1&per_page=10", roToken, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("read-only list: status %d, err %v", status, err)
	}

	items, _ := (*list)["result"].(map[string]any)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("read-only list: got %d items, want 1", len(items))
	}

	if _, ok := items[0].(map[string]any)["raw"]; ok {
		t.Fatal("list response includes raw message bytes")
	}

	for _, tc := range []struct {
		name   string
		client *http.Client
		token  string
		want   int
	}{
		{"read only", roClient, roToken, http.StatusForbidden},
		{"network manager", nmClient, nmToken, http.StatusOK},
		{"admin", client, token, http.StatusOK},
	} {
		statusCode, res, err := getRadioEvent(env.Server.URL, tc.client, tc.token, 1)
		if err != nil {
			t.Fatalf("%s get radio event: %s", tc.name, err)
		}

		_ = res.Body.Close()

		if statusCode != tc.want {
			t.Fatalf("%s get radio event: status %d, want %d", tc.name, statusCode, tc.want)
		}
	}
}
