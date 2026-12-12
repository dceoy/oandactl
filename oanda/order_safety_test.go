package oanda

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestTakeProfitOrderRequiresPrice(t *testing.T) {
	for _, tc := range []struct {
		name  string
		price Decimal
		valid bool
	}{
		{"absent", "", false},
		{"zero", "0", false},
		{"negative", "-1.1", false},
		{"valid", "1.1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := (&OrderRequest{Type: OrderTypeTakeProfit, TradeID: "1", Price: tc.price}).Validate()
			if (err == nil) != tc.valid {
				t.Errorf("Validate() = %v, valid %v", err, tc.valid)
			}
		})
	}
}

func TestTimeInForcePerOrderType(t *testing.T) {
	entry := func(typ OrderType, tif TimeInForce) *OrderRequest {
		o := &OrderRequest{Type: typ, Instrument: "EUR_USD", Units: "1", TimeInForce: tif}
		if typ != OrderTypeMarket {
			o.Price = "1.2"
		}
		if tif == GTD {
			o.GtdTime = "2030-01-02T03:04:05Z"
		}
		return o
	}
	dependent := func(typ OrderType, tif TimeInForce) *OrderRequest {
		o := &OrderRequest{Type: typ, TradeID: "1", Price: "1.1", TimeInForce: tif}
		if typ == OrderTypeTrailingStopLoss {
			o.Price, o.Distance = "", "0.01"
		}
		if tif == GTD {
			o.GtdTime = "2030-01-02T03:04:05Z"
		}
		return o
	}
	for _, typ := range OrderTypes {
		build := entry
		if !IsEntryOrderType(typ) {
			build = dependent
		}
		allowed := TimeInForcesFor(typ)
		if len(allowed) == 0 {
			t.Fatalf("%s has no time-in-force values", typ)
		}
		for _, tif := range TimeInForces {
			want := false
			for _, a := range allowed {
				want = want || a == tif
			}
			if err := build(typ, tif).Validate(); (err == nil) != want {
				t.Errorf("%s with %s: err=%v, want valid=%v", typ, tif, err, want)
			}
		}
	}
	if err := entry(OrderTypeMarketIfTouched, IOC).Validate(); err == nil || !strings.Contains(err.Error(), "GTC, GFD, GTD") {
		t.Errorf("MARKET_IF_TOUCHED IOC: %v", err)
	}
	if got := TimeInForcesFor(OrderTypeFixedPrice); got != nil {
		t.Errorf("FIXED_PRICE time in force = %v", got)
	}
}

func TestGtdTimeFormat(t *testing.T) {
	for _, tc := range []struct {
		value DateTime
		valid bool
	}{
		{"tomorrow", false},
		{"2026-12-31", false},
		{"1767139200.000000000", false},
		{"2026-12-31T00:00:00Z", true},
		{"2026-12-31T00:00:00.123456789Z", true},
		{"2026-12-31T09:00:00+09:00", true},
		{"2026-12-31T09:00:00.5-05:30", true},
		{"2030-01-02T12:00:00+09:60", false},
		{"2030-01-02T12:00:00+24:00", false},
		{"2030-01-02T12:00:00-23:59", true},
		{"2030-01-02T9:00:00Z", false},
		{"2030-01-02T12:00:00,5Z", false},
		{"2030-01-02T12:00:00.Z", false},
		{"2030-02-30T12:00:00Z", false},
		{"2030-01-02t12:00:00z", false},
	} {
		o := NewLimitOrder("EUR_USD", "1", "1.2")
		o.TimeInForce, o.GtdTime = GTD, tc.value
		if err := o.Validate(); (err == nil) != tc.valid {
			t.Errorf("gtdTime %q: err=%v, want valid=%v", tc.value, err, tc.valid)
		}
	}
	o := NewMarketOrder("EUR_USD", "1")
	o.StopLossOnFill = &StopLossDetails{Distance: "0.01", TimeInForce: GTD, GtdTime: "tomorrow"}
	if err := o.Validate(); err == nil || !strings.Contains(err.Error(), "stopLossOnFill.gtdTime") {
		t.Errorf("dependent gtdTime: %v", err)
	}
	r := TradeOrdersRequest{TakeProfit: &TakeProfitDetails{Price: "1.1", TimeInForce: GTD, GtdTime: "soon"}}
	if err := r.validate(); err == nil {
		t.Error("trade orders accepted a malformed gtdTime")
	}
}

func TestLimiterCancellationReservesNothing(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	lim := newLimiter(10, 1)
	for range 5 {
		if err := lim.wait(canceled); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled wait = %v", err)
		}
	}
	start := time.Now()
	if err := lim.wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 250*time.Millisecond {
		t.Errorf("first valid call waited %v after canceled calls", d)
	}

	// A limiter that is already several tokens in debt makes every wait
	// below sleep, however slowly the test machine runs.
	lim = &limiter{rate: 1, burst: 1, tokens: -5, last: time.Now()}
	for range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		err := lim.wait(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timed-out wait = %v", err)
		}
	}
	lim.mu.Lock()
	tokens := lim.tokens
	lim.mu.Unlock()
	if tokens < -5.5 {
		t.Errorf("abandoned waits kept their reservations: tokens=%v", tokens)
	}

	lim = &limiter{rate: 100, burst: 1, tokens: -5, last: time.Now()}
	if err := lim.wait(context.Background()); err != nil {
		t.Fatalf("throttled wait = %v", err)
	}
}

func TestLimiterCanceledWaiterDoesNotShiftOthers(t *testing.T) {
	// 20 tokens/s with burst 1 spaces releases 50ms apart. A waiter that is
	// canceled while others queue must not let two of them leave together.
	lim := newLimiter(20, 1)
	if err := lim.wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctxA, cancelA := context.WithCancel(context.Background())
	errA := make(chan error, 1)
	go func() { errA <- lim.wait(ctxA) }()
	time.Sleep(5 * time.Millisecond) // A queues first, B after it
	released := make(chan time.Time, 2)
	waiter := func() {
		if err := lim.wait(context.Background()); err != nil {
			t.Error(err)
		}
		released <- time.Now()
	}
	go waiter()
	time.Sleep(5 * time.Millisecond)
	cancelA()
	if err := <-errA; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter = %v", err)
	}
	go waiter()
	first, second := <-released, <-released
	if gap := second.Sub(first).Abs(); gap < 25*time.Millisecond {
		t.Errorf("two waiters left %v apart despite burst 1 at 20/s", gap)
	}
}

func TestClosePositionSendsUnsetSideAsNone(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  ClosePositionRequest
		want string
	}{
		{"long only", ClosePositionRequest{LongUnits: "ALL"}, `{"longUnits":"ALL","shortUnits":"NONE"}`},
		{"short only", ClosePositionRequest{ShortUnits: "5"}, `{"longUnits":"NONE","shortUnits":"5"}`},
		{"both", ClosePositionRequest{LongUnits: "2", ShortUnits: "ALL"}, `{"longUnits":"2","shortUnits":"ALL"}`},
		{"explicit none", ClosePositionRequest{LongUnits: "NONE", ShortUnits: "ALL"}, `{"longUnits":"NONE","shortUnits":"ALL"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []byte
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				got, _ = io.ReadAll(r.Body)
				_, _ = io.WriteString(w, `{}`)
			})
			if _, err := c.ClosePosition(context.Background(), "101-004-1234567-001", "EUR_USD", tc.req); err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("body = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestRawOrderRejectsAmbiguousObjects(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  string
		valid bool
	}{
		{"valid", `{"type":"MARKET","units":"1"}`, true},
		{"duplicate key", `{"type":"MARKET","units":"1","units":"2"}`, false},
		{"case variant", `{"type":"MARKET","units":"200","Units":"1"}`, false},
		{"case variant type", `{"type":"MARKET","Type":"LIMIT"}`, false},
		{"only case variant type", `{"Type":"MARKET"}`, false},
		{"non-string type", `{"type":1}`, false},
		{"not an object", `[]`, false},
		{"empty", ``, false},
		{"bad key", `{1:2}`, false},
		{"bad value", `{"type":}`, false},
		{"truncated", `{"type":"MARKET"`, false},
		{"mismatched close", `{"type":"MARKET"]`, false},
		{"trailing data", `{"type":"MARKET"} {}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateRawOrder(json.RawMessage(tc.body))
			if (err == nil) != tc.valid {
				t.Errorf("validateRawOrder(%s) = %v, want valid=%v", tc.body, err, tc.valid)
			}
			if err != nil && !errors.Is(err, ErrInvalidArgument) {
				t.Errorf("error %v is not ErrInvalidArgument", err)
			}
		})
	}
}
