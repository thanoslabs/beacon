package schedule_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/schedule"
)

func period(from, to time.Time) schedule.Period { return schedule.Period{StartsAt: from, EndsAt: to} }

// offer makes an offer of time on the primary schedule.
func (f *fixture) offer(who string, n schedule.NewSwap) schedule.Swap {
	f.t.Helper()
	n.Schedule = "primary"
	w, err := f.store.OfferSwap(context.Background(), n, f.as(who))
	if err != nil {
		f.t.Fatalf("OfferSwap: %v", err)
	}
	return w
}

func (f *fixture) accept(who, id string, in *schedule.Period) schedule.Swap {
	f.t.Helper()
	w, err := f.store.AcceptSwap(context.Background(), "primary", id, in, f.as(who))
	if err != nil {
		f.t.Fatalf("AcceptSwap: %v", err)
	}
	return w
}

func (f *fixture) cancelSwap(who, id string) schedule.Swap {
	f.t.Helper()
	w, _, err := f.store.CancelSwap(context.Background(), "primary", id, f.as(who))
	if err != nil {
		f.t.Fatalf("CancelSwap: %v", err)
	}
	return w
}

// actions returns what a person may do to a swap, from the list.
func (f *fixture) actions(who, id string) []string {
	f.t.Helper()
	swaps, err := f.store.Swaps(context.Background(), "primary", true, f.as(who))
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, w := range swaps {
		if w.ID == id {
			for _, a := range w.Actions {
				out = append(out, string(a))
			}
		}
	}
	return out
}

// refused checks that an error is a *Refused about the state of things, or
// about who asked.
func (f *fixture) refused(what string, err error, state bool) {
	f.t.Helper()
	var r *schedule.Refused
	if !errors.As(err, &r) || r.State != state {
		f.t.Errorf("%s: %v (%T), want a refusal with State %v", what, err, err, state)
	}
}

// In the fixture it is 3 January, 10:00, and Grace is on call. Linus follows
// on the 4th, Ada on the 5th, Grace on the 6th, and so on, at 09:00.

// TestSwap follows a swap of two shifts from the offer to the record: Ada
// gives the night of the 5th away and takes part of a shift of Grace's.
func TestSwap(t *testing.T) {
	f := started(t)
	from, to := day(3, 10, 0), day(8, 9, 0)
	before := f.timeline(from, to)
	calendar := f.calendar(from, to)

	within := period(day(6, 0, 0), day(8, 0, 0))
	w := f.offer(ada, schedule.NewSwap{Period: period(day(5, 18, 0), day(6, 9, 0)), ReturnWithin: &within, Reason: " a concert "})
	if w.State != schedule.SwapOffered || w.OfferedBy != ada || w.OfferedTo != nil || w.Reason != "a concert" || *w.ReturnWithin != within || w.AcceptedBy != nil || w.Return != nil {
		t.Fatalf("offer = %+v", w)
	}
	// An offer changes nobody's shift.
	equal(t, "the plan with an offer", f.timeline(from, to), before)
	equal(t, "what Ada may do", f.actions(ada, w.ID), []string{"cancel"})
	equal(t, "what Grace may do", f.actions(grace, w.ID), []string{"accept"})

	in := period(day(6, 12, 0), day(6, 20, 0))
	w = f.accept(grace, w.ID, &in)
	if w.State != schedule.SwapAccepted || *w.AcceptedBy != grace || !w.AcceptedAt.Equal(day(3, 10, 0)) || *w.Return != in {
		t.Fatalf("accepted = %+v", w)
	}
	want := []string{
		"grace Jan 3 09:00..Jan 4 09:00", "linus Jan 4 09:00..Jan 5 09:00", "ada Jan 5 09:00..Jan 5 18:00",
		"grace Jan 5 18:00..Jan 6 09:00", "grace Jan 6 09:00..Jan 6 12:00", "ada Jan 6 12:00..Jan 6 20:00", "grace Jan 6 20:00..Jan 7 09:00",
		"linus Jan 7 09:00..Jan 8 09:00",
	}
	trimmed := func() []string {
		var out []string
		for _, l := range f.timeline(from, to) {
			out = append(out, strings.Join(strings.Fields(l)[:6], " "))
		}
		return out
	}
	equal(t, "the plan", trimmed(), want)
	// The feeds show the same, and the shifts that were cut keep their
	// identifiers.
	after := f.calendar(from, to)
	var feed []string
	for _, line := range after {
		feed = append(feed, line)
	}
	slices.SortFunc(feed, func(a, b string) int {
		return strings.Compare(strings.SplitN(a, " ", 2)[1], strings.SplitN(b, " ", 2)[1])
	})
	equal(t, "the calendar feed", feed, want)
	for id := range calendar {
		if after[id] == "" {
			t.Errorf("the shift %s is gone from the feed", id)
		}
	}
	own, err := f.store.PersonCalendar(context.Background(), f.userID(ada), from, to)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "Ada's own feed has the return", slices.Sorted(func(yield func(string) bool) {
		for _, line := range f.byID(own) {
			if !yield(line) {
				return
			}
		}
	}), []string{"ada Jan 5 09:00..Jan 5 18:00", "ada Jan 6 12:00..Jan 6 20:00"})

	// Both sides are overrides that name the swap.
	overrides, err := f.store.Overrides(context.Background(), "primary", false)
	if err != nil || len(overrides) != 2 {
		t.Fatalf("overrides = %+v, %v", overrides, err)
	}
	for i, who := range []string{grace, ada} {
		if o := overrides[i]; o.SwapID != w.ID || o.User != who || o.CreatedBy != grace || o.Reason != "a concert" {
			t.Errorf("override %d = %+v", i, o)
		}
	}

	// And it happens.
	for _, step := range []struct {
		at   time.Time
		want string
	}{{day(5, 17, 59), "ada"}, {day(5, 18, 0), "grace"}, {day(6, 11, 59), "grace"}, {day(6, 12, 0), "ada"}, {day(6, 20, 0), "grace"}, {day(7, 9, 0), "linus"}} {
		f.advance(step.at)
		if got := f.onCall("primary"); got != step.want {
			t.Errorf("at %s %s is on call, want %s", step.at.Format("Jan 2 15:04"), got, step.want)
		}
	}
	if swaps, err := f.store.Swaps(context.Background(), "primary", false, f.as(ada)); err != nil || len(swaps) != 0 {
		t.Errorf("a swap that is over is listed: %+v, %v", swaps, err)
	}
}

// TestCancelSwap: either side can cancel until the first of the two shifts
// begins. Both halves go together.
func TestCancelSwap(t *testing.T) {
	for _, who := range []string{ada, grace} {
		f := started(t)
		from, to := day(3, 10, 0), day(8, 9, 0)
		before := f.timeline(from, to)
		within := period(day(3, 0, 0), day(8, 0, 0))
		in := period(day(6, 9, 0), day(7, 9, 0))
		w := f.offer(ada, schedule.NewSwap{Period: period(day(5, 9, 0), day(6, 9, 0)), ReturnWithin: &within})
		f.accept(grace, w.ID, &in)
		_, _, err := f.store.CancelSwap(context.Background(), "primary", w.ID, f.as(linus))
		f.refused("a third person cancels", err, false)
		_, _, err = f.store.CancelSwap(context.Background(), "primary", w.ID, access.Principal{TokenID: f.token("bot")})
		f.refused("a token cancels", err, false)

		f.advance(day(5, 8, 59))
		for range 2 {
			w = f.cancelSwap(who, w.ID)
			if w.State != schedule.SwapCancelled || *w.CancelledBy != who || !w.CancelledAt.Equal(day(5, 8, 59)) || *w.AcceptedBy != grace || len(w.Actions) != 0 {
				t.Errorf("cancelled = %+v", w)
			}
		}
		equal(t, "the plan after "+who+" cancelled", f.timeline(day(5, 8, 59), to), before[1:])
		f.advance(day(5, 9, 0))
		if got := f.onCall("primary"); got != "ada" {
			t.Errorf("%s is on call, want ada", got)
		}
	}
}

// TestSwapThatHasBegunStays: once the first of the two shifts has begun,
// neither half can be taken back, not by way of its override either. The
// return may come first.
func TestSwapThatHasBegunStays(t *testing.T) {
	f := started(t)
	within := period(day(3, 0, 0), day(9, 0, 0))
	// Linus takes Ada's 8th, which is later, for his own 7th.
	in := period(day(7, 9, 0), day(8, 9, 0))
	w := f.offer(ada, schedule.NewSwap{Period: period(day(8, 9, 0), day(9, 9, 0)), ReturnWithin: &within})
	f.accept(linus, w.ID, &in)
	overrides, err := f.store.Overrides(context.Background(), "primary", false)
	if err != nil || len(overrides) != 2 {
		t.Fatalf("overrides = %+v, %v", overrides, err)
	}
	remove := func(when string) {
		t.Helper()
		for _, o := range overrides {
			if _, err := f.store.CancelOverride(context.Background(), "primary", o.ID); !errors.Is(err, schedule.ErrPartOfSwap) {
				t.Errorf("%s, removing the override of %s: %v, want ErrPartOfSwap", when, o.User, err)
			}
		}
	}
	remove("before the swap")
	f.advance(day(7, 9, 0))
	if got := f.onCall("primary"); got != "ada" {
		t.Errorf("%s is on call, want ada in return", got)
	}
	remove("during the return")
	for _, who := range []string{ada, linus} {
		_, _, err := f.store.CancelSwap(context.Background(), "primary", w.ID, f.as(who))
		f.refused(who+" cancels a swap that has begun", err, true)
		equal(t, "what "+who+" may do", f.actions(who, w.ID), nil)
	}
	// An override on top is the way out.
	f.override(grace, day(8, 9, 0), day(8, 12, 0))
	f.advance(day(8, 9, 0))
	if got := f.onCall("primary"); got != "grace" {
		t.Errorf("%s is on call, want grace", got)
	}
	f.advance(day(8, 12, 0))
	if got := f.onCall("primary"); got != "linus" {
		t.Errorf("%s is on call, want linus", got)
	}
	// Removing an override that is over is no change, as ever.
	f.advance(day(9, 9, 0))
	if _, err := f.store.CancelOverride(context.Background(), "primary", overrides[0].ID); err != nil {
		t.Errorf("removing an override that is over: %v", err)
	}
}

// TestOffersThatAreWithdrawnOrRunOut change nothing.
func TestOffersThatAreWithdrawnOrRunOut(t *testing.T) {
	f := started(t)
	shift := period(day(5, 9, 0), day(6, 9, 0))
	w := f.offer(ada, schedule.NewSwap{Period: shift})
	_, err := f.store.OfferSwap(context.Background(), schedule.NewSwap{Schedule: "primary", Period: period(day(5, 12, 0), day(5, 13, 0))}, f.as(ada))
	f.refused("the same time twice", err, true)
	_, _, err = f.store.CancelSwap(context.Background(), "primary", w.ID, f.as(grace))
	f.refused("cancelling an offer to everyone that is not one's own", err, false)
	f.cancelSwap(ada, w.ID)
	_, err = f.store.AcceptSwap(context.Background(), "primary", w.ID, nil, f.as(grace))
	f.refused("accepting what was withdrawn", err, true)

	// Whoever an offer is for can turn it down.
	w = f.offer(ada, schedule.NewSwap{Period: shift, OfferedTo: "Grace@Example.com"})
	equal(t, "what Grace may do", f.actions(grace, w.ID), []string{"accept", "cancel"})
	equal(t, "what Linus may do", f.actions(linus, w.ID), nil)
	_, err = f.store.AcceptSwap(context.Background(), "primary", w.ID, nil, f.as(linus))
	f.refused("accepting what is offered to another", err, false)
	if w = f.cancelSwap(grace, w.ID); *w.CancelledBy != grace {
		t.Errorf("declined = %+v", w)
	}
	// Once more, as when the answer to the first time was lost, and by the
	// other person. Neither changes who cancelled it.
	for _, who := range []string{grace, ada} {
		if w, changed, err := f.store.CancelSwap(context.Background(), "primary", w.ID, f.as(who)); err != nil || changed || *w.CancelledBy != grace {
			t.Errorf("%s cancels again: %+v, changed %v, %v", who, w, changed, err)
		}
	}

	w = f.offer(ada, schedule.NewSwap{Period: shift})
	f.advance(day(5, 9, 0))
	_, err = f.store.AcceptSwap(context.Background(), "primary", w.ID, nil, f.as(grace))
	f.refused("accepting a shift that has begun", err, true)
	_, _, err = f.store.CancelSwap(context.Background(), "primary", w.ID, f.as(ada))
	f.refused("cancelling an offer whose time has come", err, true)
	swaps, err := f.store.Swaps(context.Background(), "primary", true, f.as(ada))
	if err != nil || len(swaps) != 3 {
		t.Fatalf("swaps = %+v, %v", swaps, err)
	}
	states := map[schedule.SwapState]int{}
	for _, w := range swaps {
		states[w.State]++
	}
	if states[schedule.SwapCancelled] != 2 || states[schedule.SwapExpired] != 1 {
		t.Errorf("states = %v", states)
	}
	if got := f.onCall("primary"); got != "ada" {
		t.Errorf("%s is on call, want ada", got)
	}
}

// TestReturnNeedsConsent: whoever offers says whether and when they take
// time in return, and gets nothing else.
func TestReturnNeedsConsent(t *testing.T) {
	f := started(t)
	shift := period(day(5, 9, 0), day(6, 9, 0))
	accept := func(id string, in schedule.Period) error {
		_, err := f.store.AcceptSwap(context.Background(), "primary", id, &in, f.as(grace))
		return err
	}
	field := func(err error) string {
		var bad *schedule.Error
		if errors.As(err, &bad) {
			return bad.Field
		}
		return ""
	}
	w := f.offer(ada, schedule.NewSwap{Period: shift})
	if err := accept(w.ID, period(day(6, 9, 0), day(7, 9, 0))); field(err) != "return" {
		t.Errorf("a return that was not asked for: %v", err)
	}
	f.cancelSwap(ada, w.ID)

	within := period(day(6, 12, 0), day(9, 12, 0))
	w = f.offer(ada, schedule.NewSwap{Period: shift, ReturnWithin: &within})
	for name, tc := range map[string]struct {
		in    schedule.Period
		field string
	}{
		"before the dates":     {period(day(6, 11, 59), day(6, 18, 0)), "return.starts_at"},
		"after the dates":      {period(day(9, 9, 0), day(9, 12, 1)), "return.ends_at"},
		"another one's shift":  {period(day(7, 9, 0), day(8, 9, 0)), "return.starts_at"},
		"partly another one's": {period(day(6, 12, 0), day(7, 9, 1)), "return.starts_at"},
		"backwards":            {period(day(6, 18, 0), day(6, 12, 0)), "return.ends_at"},
		"a shift in progress":  {period(day(3, 12, 0), day(3, 18, 0)), "return.starts_at"},
		"without a start":      {period(time.Time{}, day(6, 18, 0)), "return.starts_at"},
		"without an end":       {period(day(6, 18, 0), time.Time{}), "return.ends_at"},
	} {
		if err := accept(w.ID, tc.in); field(err) != tc.field {
			t.Errorf("%s: %v, want one about %s", name, err, tc.field)
		}
	}
	// Nothing was changed by any of that, and the edges themselves are in.
	if err := accept(w.ID, period(day(6, 12, 0), day(7, 9, 0))); err != nil {
		t.Errorf("a return inside the dates: %v", err)
	}
}

func TestOfferSwapRefusesWhatCannotBeOffered(t *testing.T) {
	f := started(t)
	f.override("ken@example.com", day(5, 12, 0), day(5, 14, 0))
	later := day(9, 0, 0)
	for name, tc := range map[string]struct {
		n     schedule.NewSwap
		field string
	}{
		"no start":                 {schedule.NewSwap{Period: period(time.Time{}, day(6, 9, 0))}, "starts_at"},
		"no end":                   {schedule.NewSwap{Period: period(day(5, 9, 0), time.Time{})}, "ends_at"},
		"backwards":                {schedule.NewSwap{Period: period(day(5, 10, 0), day(5, 9, 0))}, "ends_at"},
		"the past":                 {schedule.NewSwap{Period: period(day(1, 13, 0), day(1, 14, 0))}, "starts_at"},
		"too far ahead":            {schedule.NewSwap{Period: period(day(400, 0, 0), day(401, 0, 0))}, "starts_at"},
		"another one's shift":      {schedule.NewSwap{Period: period(day(4, 9, 0), day(5, 9, 0))}, "starts_at"},
		"longer than the shift":    {schedule.NewSwap{Period: period(day(5, 14, 0), day(6, 9, 1))}, "starts_at"},
		"covered by an override":   {schedule.NewSwap{Period: period(day(5, 9, 0), day(6, 9, 0))}, "starts_at"},
		"to oneself":               {schedule.NewSwap{Period: period(day(5, 14, 0), day(6, 9, 0)), OfferedTo: ada}, "offered_to"},
		"to nobody in it":          {schedule.NewSwap{Period: period(day(5, 14, 0), day(6, 9, 0)), OfferedTo: "ken@example.com"}, "offered_to"},
		"a long reason":            {schedule.NewSwap{Period: period(day(5, 14, 0), day(6, 9, 0)), Reason: strings.Repeat("x", 501)}, "reason"},
		"a return without a start": {schedule.NewSwap{Period: period(day(5, 14, 0), day(6, 9, 0)), ReturnWithin: &schedule.Period{EndsAt: later}}, "return_within.starts_at"},
		"a return without an end":  {schedule.NewSwap{Period: period(day(5, 14, 0), day(6, 9, 0)), ReturnWithin: &schedule.Period{StartsAt: later}}, "return_within.ends_at"},
		"a return in the past":     {schedule.NewSwap{Period: period(day(5, 14, 0), day(6, 9, 0)), ReturnWithin: &schedule.Period{StartsAt: day(1, 0, 0), EndsAt: day(2, 0, 0)}}, "return_within.ends_at"},
		"a return backwards":       {schedule.NewSwap{Period: period(day(5, 14, 0), day(6, 9, 0)), ReturnWithin: &schedule.Period{StartsAt: later, EndsAt: later}}, "return_within.ends_at"},
	} {
		tc.n.Schedule = "primary"
		_, err := f.store.OfferSwap(context.Background(), tc.n, f.as(ada))
		var bad *schedule.Error
		if !errors.As(err, &bad) || bad.Field != tc.field {
			t.Errorf("%s: %v, want an error about %s", name, err, tc.field)
		}
	}
	// Grace's shift is in progress; what is left of it cannot be offered.
	_, err := f.store.OfferSwap(context.Background(), schedule.NewSwap{Schedule: "primary", Period: period(day(3, 18, 0), day(4, 9, 0))}, f.as(grace))
	var bad *schedule.Error
	if !errors.As(err, &bad) || bad.Field != "starts_at" {
		t.Errorf("the rest of a shift in progress: %v", err)
	}
	if _, err := f.store.OfferSwap(context.Background(), schedule.NewSwap{Schedule: "nope", Period: period(day(5, 14, 0), day(6, 9, 0))}, f.as(ada)); !errors.Is(err, schedule.ErrNotFound) {
		t.Errorf("an unknown schedule: %v", err)
	}
	_, err = f.store.OfferSwap(context.Background(), schedule.NewSwap{Schedule: "primary", Period: period(day(5, 14, 0), day(6, 9, 0))}, access.Principal{TokenID: f.token("bot")})
	f.refused("a token", err, false)
}

// TestAcceptAfterTheScheduleChanged: an offer of time that is no longer
// one's own cannot be accepted, and comes back when it is again.
func TestAcceptAfterTheScheduleChanged(t *testing.T) {
	f := started(t)
	w := f.offer(ada, schedule.NewSwap{Period: period(day(5, 9, 0), day(6, 9, 0))})
	o := f.override(linus, day(5, 20, 0), day(5, 22, 0))
	_, err := f.store.AcceptSwap(context.Background(), "primary", w.ID, nil, f.as(grace))
	f.refused("an override since", err, true)
	_, err = f.store.AcceptSwap(context.Background(), "primary", w.ID, nil, f.as("ken@example.com"))
	f.refused("somebody who is not in the rotation", err, false)
	_, err = f.store.AcceptSwap(context.Background(), "primary", w.ID, nil, f.as(ada))
	f.refused("one's own offer", err, false)
	if _, err := f.store.CancelOverride(context.Background(), "primary", o.ID); err != nil {
		t.Fatal(err)
	}
	f.accept(grace, w.ID, nil)
}

// TestAnOfferIsAcceptedOnce however many ask at the same moment, on
// whichever replica, and however the author changes their mind.
func TestAnOfferIsAcceptedOnce(t *testing.T) {
	f := started(t)
	for d := range 5 {
		w := f.offer(ada, schedule.NewSwap{Period: period(day(5+3*d, 9, 0), day(6+3*d, 9, 0))})
		people := []string{grace, linus, grace, linus}
		var (
			wg       sync.WaitGroup
			mu       sync.Mutex
			accepted int
		)
		for _, who := range people {
			store, as := f.restart(), f.as(who)
			wg.Go(func() {
				_, err := store.AcceptSwap(context.Background(), "primary", w.ID, nil, as)
				mu.Lock()
				defer mu.Unlock()
				if err == nil {
					accepted++
				} else {
					f.refused("too late", err, true)
				}
			})
		}
		store, as := f.restart(), f.as(ada)
		wg.Go(func() {
			if _, _, err := store.CancelSwap(context.Background(), "primary", w.ID, as); err != nil {
				t.Errorf("CancelSwap: %v", err)
			}
		})
		wg.Wait()
		var inForce, all int
		if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE cancelled_at IS NULL), count(*) FROM schedule_overrides WHERE swap_id = $1`, w.ID).Scan(&inForce, &all); err != nil {
			t.Fatal(err)
		}
		if accepted > 1 || all != accepted || inForce != 0 {
			t.Errorf("accepted %d times, with %d overrides of which %d hold after the swap was cancelled", accepted, all, inForce)
		}
	}
}

// TestReturnLeavesTimeToSeeIt: nobody tells whoever offered about a shift in
// return, so it begins a day after the acceptance at the earliest.
func TestReturnLeavesTimeToSeeIt(t *testing.T) {
	f := started(t)
	within := period(day(3, 0, 0), day(20, 0, 0))
	w := f.offer(ada, schedule.NewSwap{Period: period(day(5, 9, 0), day(6, 9, 0)), ReturnWithin: &within})
	in := period(day(4, 9, 59), day(5, 9, 0))
	_, err := f.store.AcceptSwap(context.Background(), "primary", w.ID, &in, f.as(linus))
	var bad *schedule.Error
	if !errors.As(err, &bad) || bad.Field != "return.starts_at" {
		t.Errorf("a return in less than a day: %v", err)
	}
	in = period(day(4, 10, 0), day(5, 9, 0))
	f.accept(linus, w.ID, &in)
}

// TestReturnToSomebodyWhoLeftTheRotation is refused. They can still give
// their shift away.
func TestReturnToSomebodyWhoLeftTheRotation(t *testing.T) {
	f := started(t)
	f.override(ada, day(10, 9, 0), day(11, 9, 0))
	within := period(day(3, 0, 0), day(20, 0, 0))
	w := f.offer(ada, schedule.NewSwap{Period: period(day(10, 9, 0), day(11, 9, 0)), ReturnWithin: &within})
	f.apply(rota("primary", "UTC", grace, linus))
	f.advance(day(4, 10, 0))
	in := period(day(6, 9, 0), day(7, 9, 0))
	who := grace
	if strings.HasPrefix(f.timeline(in.StartsAt, in.EndsAt)[0], "linus") {
		who = linus
	}
	_, err := f.store.AcceptSwap(context.Background(), "primary", w.ID, &in, f.as(who))
	f.refused("a return to somebody who left", err, true)
	f.accept(who, w.ID, nil)
}

// TestSwapThatWasPassedOn: what a swap gave was given on in a later swap.
// The first can then not be cancelled, because one side of it would stay
// with the third person. Once the later one is cancelled it can be again.
func TestSwapThatWasPassedOn(t *testing.T) {
	first, back := period(day(5, 9, 0), day(6, 9, 0)), period(day(6, 9, 0), day(7, 9, 0))
	for name, tc := range map[string]struct {
		giver string
		on    schedule.Period
	}{
		"the shift":          {grace, first},
		"part of the shift":  {grace, period(day(5, 20, 0), day(5, 22, 0))},
		"the return":         {ada, back},
		"part of the return": {ada, period(day(6, 20, 0), day(7, 9, 0))},
	} {
		t.Run(name, func(t *testing.T) {
			f := started(t)
			before := f.timeline(day(4, 10, 0), day(9, 9, 0))
			within := period(day(3, 0, 0), day(20, 0, 0))
			w := f.offer(ada, schedule.NewSwap{Period: first, ReturnWithin: &within})
			f.accept(grace, w.ID, &back)
			swapped := f.timeline(day(4, 10, 0), day(9, 9, 0))
			later := f.offer(tc.giver, schedule.NewSwap{Period: tc.on})
			equal(t, "what Ada may do while it is only offered", f.actions(ada, w.ID), []string{"cancel"})
			f.accept(linus, later.ID, nil)
			passed := f.timeline(day(4, 10, 0), day(9, 9, 0))
			for _, who := range []string{ada, grace} {
				equal(t, "what "+who+" may do", f.actions(who, w.ID), nil)
				_, _, err := f.store.CancelSwap(context.Background(), "primary", w.ID, f.as(who))
				f.refused(who+" cancels the first", err, true)
			}
			equal(t, "the plan", f.timeline(day(4, 10, 0), day(9, 9, 0)), passed)
			f.cancelSwap(linus, later.ID)
			equal(t, "the plan without the later swap", f.timeline(day(4, 10, 0), day(9, 9, 0)), swapped)
			f.cancelSwap(ada, w.ID)
			equal(t, "the plan without either", f.timeline(day(4, 10, 0), day(9, 9, 0)), before)
		})
	}
}

// TestOverrideOnTopDoesNotKeepASwap: an override that belongs to no swap
// stays when the swap beneath it is cancelled.
func TestOverrideOnTopDoesNotKeepASwap(t *testing.T) {
	f := started(t)
	w := f.offer(ada, schedule.NewSwap{Period: period(day(5, 9, 0), day(6, 9, 0))})
	f.accept(grace, w.ID, nil)
	f.override(linus, day(5, 9, 0), day(5, 12, 0))
	f.cancelSwap(ada, w.ID)
	f.advance(day(5, 9, 0))
	if got := f.onCall("primary"); got != "linus" {
		t.Errorf("%s is on call, want linus", got)
	}
	f.advance(day(5, 12, 0))
	if got := f.onCall("primary"); got != "ada" {
		t.Errorf("%s is on call, want ada", got)
	}
}

// TestSwapsOfARemovedSchedule end with it, and do not come back with it.
func TestSwapsOfARemovedSchedule(t *testing.T) {
	f := started(t)
	ctx := context.Background()
	begun := f.offer(ada, schedule.NewSwap{Period: period(day(5, 9, 0), day(6, 9, 0)), ReturnWithin: &schedule.Period{StartsAt: day(6, 0, 0), EndsAt: day(8, 0, 0)}})
	in := period(day(6, 9, 0), day(7, 9, 0))
	f.accept(grace, begun.ID, &in)
	f.advance(day(5, 10, 0))
	accepted := f.offer(linus, schedule.NewSwap{Period: period(day(7, 9, 0), day(8, 9, 0))})
	f.accept(grace, accepted.ID, nil)
	open := f.offer(ada, schedule.NewSwap{Period: period(day(8, 9, 0), day(9, 9, 0))})

	f.apply()
	f.apply(rota("primary", "UTC", ada, grace, linus))
	swaps, err := f.store.Swaps(ctx, "primary", false, f.as(ada))
	if err != nil || len(swaps) != 0 {
		t.Errorf("swaps to come = %+v, %v; want none", swaps, err)
	}
	all, err := f.store.Swaps(ctx, "primary", true, f.as(ada))
	if err != nil || len(all) != 3 {
		t.Fatalf("swaps on record = %+v, %v", all, err)
	}
	for _, w := range all {
		switch w.ID {
		case begun.ID:
			if w.State != schedule.SwapAccepted || w.CancelledAt != nil {
				t.Errorf("the swap that had begun = %+v", w)
			}
		case accepted.ID, open.ID:
			if w.State != schedule.SwapCancelled || w.CancelledBy != nil || !w.CancelledAt.Equal(day(5, 10, 0)) || len(w.Actions) != 0 {
				t.Errorf("the swap that had not = %+v", w)
			}
		}
	}
	_, err = f.store.AcceptSwap(ctx, "primary", open.ID, nil, f.as(grace))
	f.refused("accepting an offer of the schedule that was removed", err, true)
}

// holdOverrides is somebody in the middle of a change of the overrides of
// the primary schedule. release ends it.
func (f *fixture) holdOverrides() (release func()) {
	f.t.Helper()
	ctx := context.Background()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('schedule_overrides:' || $1, 0))`, f.ids["primary"]); err != nil {
		f.t.Fatal(err)
	}
	return func() {
		f.t.Helper()
		if err := tx.Commit(ctx); err != nil {
			f.t.Fatal(err)
		}
	}
}

// apart is another replica, with connections of its own: requests that wait
// for a lock hold one each, and a small pool would have none left.
func (f *fixture) apart() *schedule.Store {
	f.t.Helper()
	pool, err := pgxpool.NewWithConfig(context.Background(), f.pool.Config())
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(pool.Close)
	store := schedule.NewStore(pool)
	store.SetClock(f.clock.Now)
	return store
}

// waits returns once so many wait for an advisory lock.
func (f *fixture) waits(want int) {
	f.t.Helper()
	f.waitsFor("advisory", want)
}

// waitsFor is waits for another kind of lock.
func (f *fixture) waitsFor(kind string, want int) {
	f.t.Helper()
	for range 1000 {
		var n int
		if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND wait_event = $1`, kind).Scan(&n); err != nil {
			f.t.Fatal(err)
		}
		if n >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatal("not enough wait for the lock")
}

// TestSwapThatWaitedPastTheBeginning: a request that waits for another while
// the shift begins finds that it has begun.
func TestSwapThatWaitedPastTheBeginning(t *testing.T) {
	shift := period(day(5, 9, 0), day(6, 9, 0))
	for name, request := range map[string]func(f *fixture, id string) error{
		"offer": func(f *fixture, _ string) error {
			_, err := f.store.OfferSwap(context.Background(), schedule.NewSwap{Schedule: "primary", Period: shift}, f.as(ada))
			return err
		},
		"accept": func(f *fixture, id string) error {
			_, err := f.store.AcceptSwap(context.Background(), "primary", id, nil, f.as(grace))
			return err
		},
		"cancel": func(f *fixture, id string) error {
			_, _, err := f.store.CancelSwap(context.Background(), "primary", id, f.as(ada))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := started(t)
			var id string
			if name != "offer" {
				id = f.offer(ada, schedule.NewSwap{Period: shift}).ID
			}
			if name == "cancel" {
				f.accept(grace, id, nil)
			}
			f.as(ada)
			f.as(grace)
			f.advance(day(5, 8, 59))
			release := f.holdOverrides()
			done := make(chan error, 1)
			go func() { done <- request(f, id) }()
			f.waits(1)
			f.advance(day(5, 9, 1))
			before := f.onCall("primary")
			release()
			err := <-done
			if name == "offer" {
				var bad *schedule.Error
				if !errors.As(err, &bad) || bad.Field != "starts_at" {
					t.Errorf("offer: %v", err)
				}
			} else {
				f.refused(name, err, true)
			}
			if got := f.onCall("primary"); got != before {
				t.Errorf("%s is on call, and it was %s", got, before)
			}
		})
	}
}

// TestCancelWithAClockThatIsBehind: the shift is on record, so the swap has
// begun, whatever the clock of this replica says.
func TestCancelWithAClockThatIsBehind(t *testing.T) {
	f := started(t)
	w := f.offer(ada, schedule.NewSwap{Period: period(day(5, 9, 0), day(6, 9, 0))})
	f.accept(grace, w.ID, nil)
	f.advance(day(5, 9, 0))
	behind := schedule.NewStore(f.pool)
	behind.SetClock(func() time.Time { return day(5, 9, 0).Add(-time.Second) })
	_, _, err := behind.CancelSwap(context.Background(), "primary", w.ID, f.as(ada))
	f.refused("cancel", err, true)
	if got := f.onCall("primary"); got != "grace" {
		t.Errorf("%s is on call, want grace", got)
	}
}

// TestCancelWaitsForAShiftThatIsBeingRecorded, however the identifier of the
// swap is written: another replica holds the row of the override while it
// records the shift, and the swap has begun when it is done.
func TestCancelWaitsForAShiftThatIsBeingRecorded(t *testing.T) {
	for name, write := range map[string]func(string) string{"as answered": strings.Clone, "in capitals": strings.ToUpper} {
		t.Run(name, func(t *testing.T) {
			f := started(t)
			ctx := context.Background()
			w := f.offer(ada, schedule.NewSwap{Period: period(day(5, 9, 0), day(6, 9, 0))})
			f.accept(grace, w.ID, nil)
			f.advance(day(5, 8, 59))
			as := f.as(ada)
			tx, err := f.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `SELECT 1 FROM schedule_overrides WHERE swap_id = $1 FOR UPDATE`, w.ID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, _, err := f.store.CancelSwap(ctx, "primary", write(w.ID), as)
				done <- err
			}()
			f.waitsFor("transactionid", 1)
			if _, err := tx.Exec(ctx, `INSERT INTO shifts (schedule_id, user_id, starts_at, kind, override_id)
				SELECT schedule_id, user_id, starts_at, 'override', id FROM schedule_overrides WHERE swap_id = $1`, w.ID); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			f.refused("cancel", <-done, true)
		})
	}
}

// TestCancelWithCapitals: an identifier is the same in capitals.
func TestCancelWithCapitals(t *testing.T) {
	f := started(t)
	w := f.offer(ada, schedule.NewSwap{Period: period(day(5, 9, 0), day(6, 9, 0))})
	f.accept(grace, w.ID, nil)
	if got := f.cancelSwap(ada, strings.ToUpper(w.ID)); got.ID != w.ID || got.State != schedule.SwapCancelled {
		t.Errorf("cancelled = %+v", got)
	}
	overrides, err := f.store.Overrides(context.Background(), "primary", false)
	if err != nil || len(overrides) != 0 {
		t.Errorf("overrides = %+v, %v; want none", overrides, err)
	}
}

// TestScheduleIsRemovedWhileSomebodyChangesIt: the configuration waits for
// whoever is changing the overrides, and whoever comes after finds no
// schedule. Nobody who pages waits for either.
func TestScheduleIsRemovedWhileSomebodyChangesIt(t *testing.T) {
	f := started(t)
	primary, other := rota("primary", "UTC", ada, grace, linus), rota("other", "UTC", linus, ada)
	f.apply(primary, other)
	ctx := context.Background()
	w := f.offer(ada, schedule.NewSwap{Period: period(day(5, 9, 0), day(6, 9, 0))})
	asGrace, asAda := f.as(grace), f.as(ada)
	id := f.ids["other"]
	release := f.holdOverrides()
	// Both found the schedule, and wait while it leaves the configuration.
	replica := f.apart()
	late := make(chan error, 2)
	go func() {
		_, err := replica.AcceptSwap(ctx, "primary", w.ID, nil, asGrace)
		late <- err
	}()
	go func() {
		_, err := replica.CreateOverride(ctx, schedule.NewOverride{Schedule: "primary", User: ada, EndsAt: day(9, 0, 0)}, asAda)
		late <- err
	}()
	f.waits(2)
	applied := make(chan struct{})
	go func() { defer close(applied); f.applyWith(replica, other) }()
	f.waits(3)
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if on, err := f.store.OnCall(short, f.pool, id); err != nil || on.Email != linus {
		t.Errorf("OnCall of the other schedule = %+v, %v while the configuration waits", on, err)
	}
	if _, err := f.store.Advance(short); err != nil {
		t.Errorf("Advance while the configuration waits: %v", err)
	}
	release()
	<-applied
	for range 2 {
		if err := <-late; !errors.Is(err, schedule.ErrNotFound) {
			t.Errorf("a change of a schedule that was removed: %v", err)
		}
	}
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM schedule_overrides WHERE cancelled_at IS NULL`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d overrides of the removed schedule hold, %v", n, err)
	}
}

func TestSwapsAPI(t *testing.T) {
	f := started(t)
	a := f.api(f.as(ada))
	const path = "/api/v1/schedules/primary/swaps"
	code, w := a.call("POST", path, `{"starts_at": "2026-01-05T10:00:00+01:00", "ends_at": "2026-01-06T09:00:00Z", "offered_to": "grace@example.com",
		"return_within": {"starts_at": "2026-01-06T00:00:00Z", "ends_at": "2026-01-08T00:00:00Z"}, "reason": "a concert"}`)
	if code != http.StatusCreated || w["state"] != "offered" || w["offered_by"] != ada || w["offered_to"] != grace || w["starts_at"] != "2026-01-05T09:00:00Z" ||
		w["return_within"].(map[string]any)["ends_at"] != "2026-01-08T00:00:00Z" || w["accepted_by"] != nil || w["return"] != nil {
		t.Fatalf("offer = %d %v", code, w)
	}
	id, _ := w["id"].(string)

	for _, tc := range []struct {
		as                 string
		method, path, body string
		code               int
		field              string
	}{
		{ada, "POST", path, `not json`, http.StatusBadRequest, ""},
		{ada, "POST", path, `{"starts_at": "2026-01-05T09:00:00Z", "ends_at": "2026-01-06T09:00:00Z", "offered_by": "grace@example.com"}`, http.StatusBadRequest, ""},
		{ada, "POST", path, `{"ends_at": "2026-01-06T09:00:00Z"}`, http.StatusBadRequest, "starts_at"},
		{ada, "POST", path, `{"starts_at": "2026-01-05T09:00:00Z", "ends_at": "2026-01-06T09:00:00Z"}`, http.StatusConflict, ""},
		{ada, "POST", path, `{"reason": "` + strings.Repeat("x", 20000) + `"}`, http.StatusRequestEntityTooLarge, ""},
		{ada, "POST", "/api/v1/schedules/nope/swaps", `{"starts_at": "2026-01-05T09:00:00Z", "ends_at": "2026-01-06T09:00:00Z"}`, http.StatusNotFound, ""},
		{ada, "GET", "/api/v1/schedules/nope/swaps", "", http.StatusNotFound, ""},
		{ada, "GET", path + "?past=maybe", "", http.StatusBadRequest, "past"},
		{ada, "GET", path + "?limit=0", "", http.StatusBadRequest, "limit"},
		{ada, "POST", path + "/" + id + "/accept", "", http.StatusForbidden, ""},
		{linus, "POST", path + "/" + id + "/accept", "", http.StatusForbidden, ""},
		{linus, "DELETE", path + "/" + id, "", http.StatusForbidden, ""},
		{grace, "POST", path + "/" + id + "/accept", `{"return": {"starts_at": "2026-01-06T09:00:00Z"}}`, http.StatusBadRequest, "return.ends_at"},
		{grace, "POST", path + "/" + id + "/accept", `{"give": 1}`, http.StatusBadRequest, ""},
		{grace, "POST", path + "/not-a-uuid/accept", "", http.StatusNotFound, ""},
		{grace, "POST", path + "/00000000-0000-4000-8000-000000000000/accept", "", http.StatusNotFound, ""},
		{grace, "DELETE", path + "/not-a-uuid", "", http.StatusNotFound, ""},
	} {
		a.as = f.as(tc.as)
		code, body := a.call(tc.method, tc.path, tc.body)
		field, _ := body["field"].(string)
		if msg, _ := body["error"].(string); code != tc.code || field != tc.field || msg == "" {
			t.Errorf("%s %s %.60s = %d %v; want %d about %q", tc.method, tc.path, tc.body, code, body, tc.code, tc.field)
		}
	}

	a.as = f.as(grace)
	code, w = a.call("POST", path+"/"+id+"/accept", `{"return": {"starts_at": "2026-01-06T09:00:00Z", "ends_at": "2026-01-07T09:00:00Z"}}`)
	if code != http.StatusOK || w["state"] != "accepted" || w["accepted_by"] != grace || w["return"].(map[string]any)["ends_at"] != "2026-01-07T09:00:00Z" {
		t.Fatalf("accept = %d %v", code, w)
	}
	// The shifts and the overrides name the swap.
	_, shifts := a.call("GET", "/api/v1/schedules/primary/shifts?from=2026-01-05T09:00:00Z&to=2026-01-07T09:00:00Z", "")
	for _, s := range shifts["shifts"].([]any) {
		if s.(map[string]any)["swap_id"] != id {
			t.Errorf("shift %v does not name the swap", s)
		}
	}
	_, overrides := a.call("GET", "/api/v1/schedules/primary/overrides", "")
	o := overrides["overrides"].([]any)[0].(map[string]any)
	if o["swap_id"] != id {
		t.Errorf("override %v does not name the swap", o)
	}
	if code, body := a.call("DELETE", "/api/v1/schedules/primary/overrides/"+o["id"].(string), ""); code != http.StatusConflict {
		t.Errorf("removing one side = %d %v, want 409", code, body)
	}
	// A token reads the swaps and may do nothing to them.
	a.as = access.Principal{TokenID: f.token("bot")}
	code, list := a.call("GET", path, "")
	if swaps, _ := list["swaps"].([]any); code != http.StatusOK || len(swaps) != 1 || len(swaps[0].(map[string]any)["actions"].([]any)) != 0 {
		t.Errorf("list as a token = %d %v", code, list)
	}
	a.as = f.as(grace)
	if code, body := a.call("DELETE", path+"/"+id, ""); code != http.StatusNoContent {
		t.Errorf("cancel = %d %v", code, body)
	}
	if _, list := a.call("GET", path, ""); len(list["swaps"].([]any)) != 0 {
		t.Errorf("a cancelled swap is listed: %v", list)
	}
	if _, list := a.call("GET", path+"?past=true", ""); len(list["swaps"].([]any)) != 1 {
		t.Errorf("a cancelled swap is not on record: %v", list)
	}
}
