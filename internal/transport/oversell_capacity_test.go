package transport

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/arctic-express/scheduler/internal/domain"
	"github.com/arctic-express/scheduler/internal/service"
)

// oversellEnv wires a single window/slot pair with the given base capacity and
// oversell ratio, plus enough registered containers to exhaust both the base
// capacity and the oversell headroom.
type oversellEnv struct {
	env    *testEnv
	router http.Handler
}

func newOversellEnv(t *testing.T, capacity int, ratio float64, containers int) *oversellEnv {
	t.Helper()
	env := newTestEnv(t)
	router := NewRouter(env.handler)

	cutoff := time.Now().Add(48 * time.Hour)
	rec := doJSON(t, router, "POST", "/api/windows", map[string]any{
		"id": "win-1", "voyage_id": "voy-1", "origin_port": "CNYTN", "destination_port": "NLRTM",
		"cutoff_time":    cutoff.Format(time.RFC3339Nano),
		"start_time":     cutoff.Add(-48 * time.Hour).Format(time.RFC3339Nano),
		"end_time":       cutoff.Add(24 * time.Hour).Format(time.RFC3339Nano),
		"capacity":       capacity,
		"oversell_ratio": ratio,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create window: expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, router, "POST", "/api/slots", map[string]any{
		"id": "slot-1", "window_id": "win-1", "voyage_id": "voy-1", "capacity": capacity,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create slot: expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	for i := 1; i <= containers; i++ {
		rec = doJSON(t, router, "POST", "/api/containers", map[string]any{
			"id":               fmt.Sprintf("c%d", i),
			"owner_id":         fmt.Sprintf("o%d", i),
			"cargo_type":       "normal",
			"destination_port": "NLRTM",
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("register container c%d: expected 201, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	return &oversellEnv{env: env, router: router}
}

// lock issues one lock request for container cN and returns the HTTP status
// together with the decoded lock result.
func (o *oversellEnv) lock(t *testing.T, n int) (int, service.LockResult) {
	t.Helper()
	rec := doJSON(t, o.router, "POST", "/api/slots/slot-1/lock", map[string]any{
		"request_id":   fmt.Sprintf("req-%d", n),
		"container_id": fmt.Sprintf("c%d", n),
		"owner_id":     fmt.Sprintf("o%d", n),
	})
	var result service.LockResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatalf("decode lock result for req-%d: %v", n, err)
	}
	return rec.Code, result
}

func (o *oversellEnv) booked(t *testing.T) int {
	t.Helper()
	o.env.store.Mu.Lock()
	defer o.env.store.Mu.Unlock()
	slot, ok := o.env.store.GetSlot("slot-1")
	if !ok {
		t.Fatal("slot-1 disappeared")
	}
	return slot.Booked
}

// TestHTTP_OversellConfirmationGrantsTenPercentHeadroom covers the peak-window
// oversell rule end to end: base capacity is bookable without confirmation, the
// request that needs oversell is waitlisted until a dispatcher confirms, and
// after confirmation the extra 10% becomes bookable.
func TestHTTP_OversellConfirmationGrantsTenPercentHeadroom(t *testing.T) {
	o := newOversellEnv(t, 10, 0.1, 13)
	defer o.env.resSvc.Close()

	// Base capacity: the first ten requests must all be locked.
	for i := 1; i <= 10; i++ {
		code, result := o.lock(t, i)
		if code != http.StatusOK || !result.Success {
			t.Fatalf("lock req-%d: expected 200/success, got %d: %+v", i, code, result)
		}
	}
	if got := o.booked(t); got != 10 {
		t.Fatalf("booked = %d, want 10 after filling base capacity", got)
	}

	// Base capacity is exhausted: this request needs oversell headroom that no
	// dispatcher has confirmed yet, so it must be waitlisted and say so.
	code, result := o.lock(t, 11)
	if code != http.StatusConflict || result.Success {
		t.Fatalf("lock req-11: expected 409/queued, got %d: %+v", code, result)
	}
	if result.QueuePosition != 1 {
		t.Fatalf("lock req-11: queue position = %d, want 1", result.QueuePosition)
	}
	if !strings.Contains(result.Message, "oversell") {
		t.Fatalf("lock req-11: message = %q, want it to state that oversell confirmation is required",
			result.Message)
	}

	// Dispatcher confirms oversell for the slot.
	rec := doJSON(t, o.router, "POST", "/api/slots/slot-1/confirm-oversell", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm oversell: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// A 10% oversell on capacity 10 means exactly one extra booking is allowed.
	code, result = o.lock(t, 12)
	if code != http.StatusOK || !result.Success {
		t.Fatalf("lock req-12 after oversell confirmation: expected 200/success, got %d: %+v", code, result)
	}
	if got := o.booked(t); got != 11 {
		t.Fatalf("booked = %d, want 11 after using the confirmed oversell headroom", got)
	}

	// The oversell headroom is now exhausted as well.
	code, result = o.lock(t, 13)
	if code != http.StatusConflict || result.Success {
		t.Fatalf("lock req-13: expected 409/queued once oversell headroom is used up, got %d: %+v",
			code, result)
	}
	if got := o.booked(t); got != 11 {
		t.Fatalf("booked = %d, want it to stay at 11", got)
	}
}

// TestHTTP_OversellHeadroomScalesWithWindowCapacity covers a larger window:
// a 10% oversell on capacity 30 must grant three extra bookings, not zero and
// not one.
func TestHTTP_OversellHeadroomScalesWithWindowCapacity(t *testing.T) {
	o := newOversellEnv(t, 30, 0.1, 5)
	defer o.env.resSvc.Close()

	// Bring the slot to its base capacity directly so the test stays focused on
	// the oversell headroom rather than on 30 individual lock requests.
	o.env.store.Mu.Lock()
	slot, _ := o.env.store.GetSlot("slot-1")
	slot.Booked = 30
	slot.Status = domain.SlotStatusLocked
	o.env.store.SaveSlot(slot)
	o.env.store.Mu.Unlock()

	code, result := o.lock(t, 1)
	if code != http.StatusConflict || result.Success {
		t.Fatalf("lock req-1 at base capacity: expected 409/queued, got %d: %+v", code, result)
	}
	if !strings.Contains(result.Message, "oversell") {
		t.Fatalf("lock req-1: message = %q, want it to state that oversell confirmation is required",
			result.Message)
	}

	rec := doJSON(t, o.router, "POST", "/api/slots/slot-1/confirm-oversell", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm oversell: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	for i := 2; i <= 4; i++ {
		code, result = o.lock(t, i)
		if code != http.StatusOK || !result.Success {
			t.Fatalf("lock req-%d after oversell confirmation: expected 200/success, got %d: %+v",
				i, code, result)
		}
	}
	if got := o.booked(t); got != 33 {
		t.Fatalf("booked = %d, want 33 (30 base + 3 oversell)", got)
	}

	code, result = o.lock(t, 5)
	if code != http.StatusConflict || result.Success {
		t.Fatalf("lock req-5: expected 409/queued beyond the oversell cap, got %d: %+v", code, result)
	}
}

// TestHTTP_WithoutConfirmationOnlyBaseCapacityIsBookable pins the negative
// case: with no dispatcher confirmation the slot never exceeds base capacity.
func TestHTTP_WithoutConfirmationOnlyBaseCapacityIsBookable(t *testing.T) {
	o := newOversellEnv(t, 2, 0.1, 4)
	defer o.env.resSvc.Close()

	for i := 1; i <= 2; i++ {
		code, result := o.lock(t, i)
		if code != http.StatusOK || !result.Success {
			t.Fatalf("lock req-%d: expected 200/success, got %d: %+v", i, code, result)
		}
	}
	for i := 3; i <= 4; i++ {
		code, result := o.lock(t, i)
		if code != http.StatusConflict || result.Success {
			t.Fatalf("lock req-%d: expected 409/queued without oversell confirmation, got %d: %+v",
				i, code, result)
		}
	}
	if got := o.booked(t); got != 2 {
		t.Fatalf("booked = %d, want 2 without oversell confirmation", got)
	}
}
