package schedule

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/config"
)

// maxListedSwaps bounds how many swaps a list returns.
const maxListedSwaps = 1000

// returnNotice is how long after an acceptance a shift in return begins at
// the earliest. Beacon does not tell whoever gets it, so they need the time
// to look.
const returnNotice = 24 * time.Hour

var (
	// ErrSwapNotFound means that the schedule has no swap with the
	// identifier.
	ErrSwapNotFound = errors.New("no such swap")
	// ErrPartOfSwap means that an override cannot be removed by itself,
	// because it is one side of a swap. The two sides go together or not at
	// all.
	ErrPartOfSwap = errors.New("this override is one side of a swap and cannot be removed by itself; cancel the swap before it begins, or create another override on top")
)

// Refused says why somebody may not do something to a swap. Its text is for
// them.
type Refused struct {
	Msg string
	// State is true when what stands in the way is the state of the swap or
	// of the schedule, and false when it is who they are.
	State bool
}

func (e *Refused) Error() string { return e.Msg }

func notYou(msg string) *Refused  { return &Refused{Msg: msg} }
func tooLate(msg string) *Refused { return &Refused{Msg: msg, State: true} }

// SwapState says where a swap is in its life.
type SwapState string

// The states. They follow from the row and the time; nothing stores them.
const (
	// SwapOffered waits for somebody to accept it.
	SwapOffered SwapState = "offered"
	// SwapAccepted is carried out by its overrides.
	SwapAccepted SwapState = "accepted"
	// SwapExpired was accepted by nobody before its time came.
	SwapExpired   SwapState = "expired"
	SwapCancelled SwapState = "cancelled"
)

// SwapAction is something that a person may do to a swap.
type SwapAction string

// The actions.
const (
	SwapAccept SwapAction = "accept"
	SwapCancel SwapAction = "cancel"
)

// Period is a stretch of time.
type Period struct {
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

// truncated returns the period as Postgres keeps it, to the microsecond, so
// that what is compared is what is kept.
func (p Period) truncated() *Period {
	return &Period{p.StartsAt.Truncate(time.Microsecond), p.EndsAt.Truncate(time.Microsecond)}
}

// Swap is time on call that somebody offers to somebody else. People are
// named by their email address, and what is not there is null.
type Swap struct {
	ID        string `json:"id"`
	Schedule  string `json:"schedule"`
	OfferedBy string `json:"offered_by"`
	// OfferedTo is the one person who may accept, or null for any member of
	// the rotation.
	OfferedTo *string   `json:"offered_to"`
	StartsAt  time.Time `json:"starts_at"`
	EndsAt    time.Time `json:"ends_at"`
	// ReturnWithin holds the dates between which the person who offers takes
	// time in return, or is null when they take none.
	ReturnWithin *Period   `json:"return_within"`
	Reason       string    `json:"reason"`
	CreatedAt    time.Time `json:"created_at"`

	AcceptedBy *string    `json:"accepted_by"`
	AcceptedAt *time.Time `json:"accepted_at"`
	// Return is the time that the person who offered takes over.
	Return *Period `json:"return"`

	// CancelledBy is null when the configuration ended the swap: its
	// schedule was removed.
	CancelledBy *string    `json:"cancelled_by"`
	CancelledAt *time.Time `json:"cancelled_at"`

	State SwapState `json:"state"`
	// Actions are what whoever asked may do to the swap now.
	Actions []SwapAction `json:"actions"`

	// recorded says that a side of the swap has a shift on record, and so
	// has begun whatever the clock of this process says.
	recorded bool
	// passedOn says that a later swap hands on some of what this one gave.
	passedOn bool
}

// begins returns when the first side of the swap begins.
func (w Swap) begins() time.Time {
	if w.Return != nil && w.Return.StartsAt.Before(w.StartsAt) {
		return w.Return.StartsAt
	}
	return w.StartsAt
}

func (w Swap) stateAt(now time.Time) SwapState {
	switch {
	case w.CancelledAt != nil:
		return SwapCancelled
	case w.AcceptedAt != nil:
		return SwapAccepted
	case now.Before(w.StartsAt):
		return SwapOffered
	}
	return SwapExpired
}

// mayAccept says why a person cannot accept the swap, or nil. members are
// the members of the rotation.
func (w Swap) mayAccept(email string, members []string) error {
	switch {
	case w.State == SwapCancelled:
		return tooLate("the offer was cancelled")
	case w.State == SwapAccepted:
		return tooLate("somebody has accepted this offer already")
	case w.State == SwapExpired:
		return tooLate("the time that was offered has begun")
	case email == w.OfferedBy:
		return notYou("this is your own offer")
	case w.OfferedTo != nil && *w.OfferedTo != email:
		return notYou("this shift is offered to somebody else")
	case !slices.Contains(members, email):
		return notYou("only a member of the rotation can accept")
	}
	return nil
}

// mayCancel says why a person cannot cancel the swap at now, or nil.
func (w Swap) mayCancel(email string, now time.Time) error {
	involved := email == w.OfferedBy || (w.AcceptedBy != nil && *w.AcceptedBy == email) ||
		// Whoever an offer is for can turn it down.
		(w.OfferedTo != nil && *w.OfferedTo == email)
	switch {
	case email == "" || !involved:
		return notYou("only the two people of a swap can cancel it")
	case w.State == SwapExpired || (w.State == SwapAccepted && (w.recorded || !now.Before(w.begins()))):
		return tooLate("the swap has begun and cannot be cancelled; an override can still change who is on call")
	case w.State == SwapAccepted && w.passedOn:
		// Whoever has the time now would keep it, and only the other side
		// would be undone.
		return tooLate("time of this swap was passed on in a later swap; that one has to be cancelled first")
	}
	return nil
}

// NewSwap is an offer that someone makes.
type NewSwap struct {
	// Schedule is the name of the schedule.
	Schedule string
	Period
	// OfferedTo is the email address of the one person who may accept, or
	// empty.
	OfferedTo string
	// ReturnWithin holds the dates between which whoever offers agrees to
	// take time in return, or is nil. It is their consent: nobody asks them
	// again, and Beacon does not tell them.
	ReturnWithin *Period
	Reason       string
}

const swapQuery = `SELECT w.id::text, s.name, b.email, t.email, w.starts_at, w.ends_at, w.return_from, w.return_until, w.reason, w.created_at,
		a.email, w.accepted_at, w.return_starts_at, w.return_ends_at, c.email, w.cancelled_at,
		EXISTS (SELECT 1 FROM shifts f JOIN schedule_overrides o ON o.id = f.override_id WHERE o.swap_id = w.id),
		EXISTS (SELECT 1 FROM schedule_overrides o JOIN schedule_overrides later ON later.schedule_id = o.schedule_id AND later.layer > o.layer
			AND later.starts_at < o.ends_at AND later.ends_at > o.starts_at
			WHERE o.swap_id = w.id AND o.cancelled_at IS NULL AND later.swap_id <> w.id AND later.cancelled_at IS NULL)
	FROM shift_swaps w JOIN schedules s ON s.id = w.schedule_id JOIN users b ON b.id = w.offered_by
		LEFT JOIN users t ON t.id = w.offered_to LEFT JOIN users a ON a.id = w.accepted_by LEFT JOIN users c ON c.id = w.cancelled_by `

func scanSwap(row pgx.Row, now time.Time) (Swap, error) {
	var (
		w                      Swap
		from, to, after, until *time.Time
	)
	err := row.Scan(&w.ID, &w.Schedule, &w.OfferedBy, &w.OfferedTo, &w.StartsAt, &w.EndsAt, &after, &until, &w.Reason, &w.CreatedAt,
		&w.AcceptedBy, &w.AcceptedAt, &from, &to, &w.CancelledBy, &w.CancelledAt, &w.recorded, &w.passedOn)
	if err != nil {
		return Swap{}, err
	}
	// Times are answered in UTC, whatever zone a request used.
	for _, t := range []*time.Time{&w.StartsAt, &w.EndsAt, &w.CreatedAt, w.AcceptedAt, w.CancelledAt} {
		if t != nil {
			*t = t.UTC()
		}
	}
	if from != nil && to != nil {
		w.Return = &Period{from.UTC(), to.UTC()}
	}
	if after != nil && until != nil {
		w.ReturnWithin = &Period{after.UTC(), until.UTC()}
	}
	w.State = w.stateAt(now)
	return w, nil
}

// describeFor fills in what the person may do to the swap.
func (w Swap) describeFor(email string, members []string, now time.Time) Swap {
	w.Actions = []SwapAction{}
	if email != "" && w.mayAccept(email, members) == nil {
		w.Actions = append(w.Actions, SwapAccept)
	}
	if w.State != SwapCancelled && w.mayCancel(email, now) == nil {
		w.Actions = append(w.Actions, SwapCancel)
	}
	return w
}

// lockOverrides makes whatever changes the overrides of a schedule take
// turns until the transaction ends, so that a swap acts on who is on call
// and not on who was a moment ago.
func lockOverrides(ctx context.Context, tx pgx.Tx, scheduleID string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('schedule_overrides:' || $1, 0))`, scheduleID); err != nil {
		return fmt.Errorf("lock the overrides of the schedule: %w", err)
	}
	return nil
}

// lockSchedule finds a running schedule by its name and makes whatever
// changes its overrides take turns. The schedule may have left the
// configuration while this waited, so it is looked for once more.
func lockSchedule(ctx context.Context, tx pgx.Tx, name string) (id string, err error) {
	if id, err = findSchedule(ctx, tx, name); err != nil {
		return "", err
	}
	if err := lockOverrides(ctx, tx, id); err != nil {
		return "", err
	}
	return findSchedule(ctx, tx, name)
}

// rotationMembers returns the addresses in the rotation of a schedule, the
// one in force and the one that is to take over.
func rotationMembers(ctx context.Context, q querier, scheduleID string) ([]string, error) {
	pos, err := scanPosition(q.QueryRow(ctx, `SELECT `+positionColumns+` FROM schedule_positions p WHERE schedule_id = $1`, scheduleID))
	if err != nil {
		return nil, fmt.Errorf("read the members of the rotation: %w", err)
	}
	members := slices.Clone(pos.Definition.Members)
	if pos.Pending != nil {
		members = append(members, pos.Pending.Members...)
	}
	return members, nil
}

func emailOf(ctx context.Context, q querier, userID string) (email string, err error) {
	if userID == "" {
		return "", nil
	}
	if err := q.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, userID).Scan(&email); err != nil {
		return "", fmt.Errorf("read user: %w", err)
	}
	return email, nil
}

// checkPeriod refuses a period that a swap cannot have. prefix goes before
// the names of the fields.
func checkPeriod(p Period, prefix string, now time.Time) error {
	switch {
	case p.StartsAt.IsZero():
		return invalid(prefix+"starts_at", "is required")
	case p.EndsAt.IsZero():
		return invalid(prefix+"ends_at", "is required")
	case !p.StartsAt.After(now):
		return invalid(prefix+"starts_at", "must be in the future: a shift that has begun cannot be swapped")
	case !p.EndsAt.After(p.StartsAt):
		return invalid(prefix+"ends_at", "must be after starts_at")
	case p.StartsAt.Sub(now) > MaxOverrideLength:
		return invalid(prefix+"starts_at", "must be within a year from now")
	case p.EndsAt.Sub(p.StartsAt) > MaxOverrideLength:
		return invalid(prefix+"ends_at", "a swap may last at most a year")
	}
	return nil
}

// isOnCall reports whether one person will be on call for a schedule during
// the whole of a period, in shifts that have not begun. It asks the
// timeline, so it counts overrides and other swaps.
func (s *Store) isOnCall(ctx context.Context, tx pgx.Tx, scheduleID, email string, p Period, now time.Time) (bool, error) {
	shifts, err := s.timeline(ctx, tx, scheduleID, p.StartsAt, p.EndsAt)
	if err != nil {
		return false, err
	}
	// The shifts are in order and never overlap.
	covered := p.StartsAt
	for _, shift := range shifts {
		if shift.User != email || shift.StartsAt.After(covered) || !shift.StartsAt.After(now) {
			return false, nil
		}
		covered = shift.EndsAt
	}
	return !covered.Before(p.EndsAt), nil
}

// OfferSwap stores an offer that by makes of time on which they are on
// call. It changes nobody's shift until somebody accepts it.
//
// It returns ErrNotFound when no schedule has the name, an *Error when
// something is wrong with the request, and a *Refused when by cannot offer.
func (s *Store) OfferSwap(ctx context.Context, n NewSwap, by access.Principal) (Swap, error) {
	reason := strings.TrimSpace(n.Reason)
	if utf8.RuneCountInString(reason) > MaxReasonLength || !utf8.ValidString(reason) || strings.ContainsRune(reason, 0) {
		return Swap{}, invalid("reason", "must be text of at most %d characters", MaxReasonLength)
	}
	if by.UserID == "" {
		return Swap{}, notYou("an API token is not a person and has no shifts; sign in as the person")
	}
	return s.changeSwap(ctx, n.Schedule, by, func(ctx context.Context, tx pgx.Tx, c swapContext) (id string, err error) {
		now := c.now
		n.Period = *n.truncated()
		if err := checkPeriod(n.Period, "", now); err != nil {
			return "", err
		}
		var after, until *time.Time
		if in := n.ReturnWithin; in != nil {
			in = in.truncated()
			switch {
			case in.StartsAt.IsZero():
				return "", invalid("return_within.starts_at", "is required: the first moment at which you take a shift in return")
			case in.EndsAt.IsZero():
				return "", invalid("return_within.ends_at", "is required: when the last shift that you take in return must be over")
			case !in.EndsAt.After(now):
				return "", invalid("return_within.ends_at", "must be in the future")
			case !in.EndsAt.After(in.StartsAt):
				return "", invalid("return_within.ends_at", "must be after starts_at")
			case in.EndsAt.Sub(now) > 2*MaxOverrideLength:
				return "", invalid("return_within.ends_at", "must be within two years from now")
			}
			after, until = &in.StartsAt, &in.EndsAt
		}
		var to string
		if email := config.NormalizeEmail(n.OfferedTo); email != "" {
			switch {
			case email == c.email:
				return "", invalid("offered_to", "is you; name another member of the rotation, or nobody to offer the shift to every member")
			case !slices.Contains(c.members, email):
				return "", invalid("offered_to", "is not a member of the rotation")
			}
			users, err := usersByEmail(ctx, tx, []string{email})
			if err != nil {
				return "", err
			}
			if to = users[email]; to == "" {
				return "", invalid("offered_to", "no user has this email address; a person becomes a user when they first sign in")
			}
		}
		onCall, err := s.isOnCall(ctx, tx, c.scheduleID, c.email, n.Period, now)
		if err != nil {
			return "", err
		}
		if !onCall {
			return "", invalid("starts_at", "you can offer only time on which you will be on call, in a shift that has not begun")
		}
		var twice bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM shift_swaps WHERE schedule_id = $1 AND offered_by = $2
			AND accepted_at IS NULL AND cancelled_at IS NULL AND starts_at < $4 AND ends_at > $3)`, c.scheduleID, by.UserID, n.StartsAt, n.EndsAt).Scan(&twice); err != nil {
			return "", fmt.Errorf("look for other offers: %w", err)
		}
		if twice {
			return "", tooLate("you have offered some of this time already; cancel that offer first")
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO shift_swaps (schedule_id, offered_by, offered_to, starts_at, ends_at, return_from, return_until, reason, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id::text`,
			c.scheduleID, by.UserID, nullable(to), n.StartsAt, n.EndsAt, after, until, reason, now).Scan(&id)
		return id, err
	})
}

// AcceptSwap makes by take the time that a swap offers, and gives the person
// who offered it the time in, when that is not nil. Both become overrides
// that name the swap, in the transaction that records the acceptance.
//
// It returns ErrNotFound or ErrSwapNotFound when there is no such schedule
// or swap, an *Error when something is wrong with the request, and a
// *Refused when the swap cannot be accepted, or not by them.
func (s *Store) AcceptSwap(ctx context.Context, scheduleName, id string, in *Period, by access.Principal) (Swap, error) {
	if by.UserID == "" {
		return Swap{}, notYou("an API token is not a person and cannot be on call; sign in as the person")
	}
	return s.changeSwap(ctx, scheduleName, by, func(ctx context.Context, tx pgx.Tx, c swapContext) (string, error) {
		now := c.now
		w, offeredBy, err := lockSwap(ctx, tx, c.scheduleID, id, now)
		if err != nil {
			return "", err
		}
		if err := w.mayAccept(c.email, c.members); err != nil {
			return "", err
		}
		// Since the offer an override or a change of the rotation may have
		// put somebody else on call.
		onCall, err := s.isOnCall(ctx, tx, c.scheduleID, w.OfferedBy, Period{w.StartsAt, w.EndsAt}, now)
		if err != nil {
			return "", err
		}
		if !onCall {
			return "", tooLate("the schedule has changed since: whoever offered this time is no longer on call for all of it")
		}
		var from, to *time.Time
		if in != nil {
			in = in.truncated()
			within := w.ReturnWithin
			if within == nil {
				return "", invalid("return", "whoever offered this shift does not take one in return")
			}
			if !slices.Contains(c.members, w.OfferedBy) {
				return "", tooLate("whoever offered this shift has left the rotation and takes none in return; accept it without one")
			}
			if err := checkPeriod(*in, "return.", now); err != nil {
				return "", err
			}
			switch {
			case in.StartsAt.Before(now.Add(returnNotice)):
				return "", invalid("return.starts_at", "must be at least 24 hours from now: Beacon sends no message, and whoever offered needs the time to see it")
			case in.StartsAt.Before(within.StartsAt):
				return "", invalid("return.starts_at", "is before the dates between which whoever offered takes a shift in return")
			case in.EndsAt.After(within.EndsAt):
				return "", invalid("return.ends_at", "is after the dates between which whoever offered takes a shift in return")
			}
			onCall, err := s.isOnCall(ctx, tx, c.scheduleID, c.email, *in, now)
			if err != nil {
				return "", err
			}
			if !onCall {
				return "", invalid("return.starts_at", "you can give only time on which you will be on call, in a shift that has not begun")
			}
			from, to = &in.StartsAt, &in.EndsAt
		}
		if _, err := tx.Exec(ctx, `UPDATE shift_swaps SET accepted_by = $2, accepted_at = $3, return_starts_at = $4, return_ends_at = $5 WHERE id = $1`,
			w.ID, by.UserID, now, from, to); err != nil {
			return "", fmt.Errorf("record the acceptance: %w", err)
		}
		const cover = `INSERT INTO schedule_overrides (schedule_id, user_id, starts_at, ends_at, created_by, reason, created_at, swap_id) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`
		if _, err := tx.Exec(ctx, cover, c.scheduleID, by.UserID, w.StartsAt, w.EndsAt, by.UserID, w.Reason, now, w.ID); err != nil {
			return "", fmt.Errorf("create the override of the swap: %w", err)
		}
		if in != nil {
			if _, err := tx.Exec(ctx, cover, c.scheduleID, offeredBy, in.StartsAt, in.EndsAt, by.UserID, w.Reason, now, w.ID); err != nil {
				return "", fmt.Errorf("create the override of the return: %w", err)
			}
		}
		return w.ID, nil
	})
}

// CancelSwap withdraws an offer, turns one down, or takes back an accepted
// swap together with its overrides. That is possible until the first side of
// the swap begins, and while no later swap has passed on any of its time.
// Cancelling a swap twice changes nothing and is not an error; changed is
// then false. It returns the same errors as AcceptSwap.
func (s *Store) CancelSwap(ctx context.Context, scheduleName, id string, by access.Principal) (w Swap, changed bool, err error) {
	w, err = s.changeSwap(ctx, scheduleName, by, func(ctx context.Context, tx pgx.Tx, c swapContext) (string, error) {
		now := c.now
		w, _, err := lockSwap(ctx, tx, c.scheduleID, id, now)
		if err != nil {
			return "", err
		}
		// A replica whose clock is ahead may be recording a side of the swap
		// at this moment. It holds the row of the override while it does, so
		// that once these are held what is read next is true until the end.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM schedule_overrides WHERE swap_id = $1 ORDER BY id FOR UPDATE`, w.ID); err != nil {
			return "", fmt.Errorf("lock the overrides of the swap: %w", err)
		}
		if w, err = scanSwap(tx.QueryRow(ctx, swapQuery+`WHERE w.id = $1`, w.ID), now); err != nil {
			return "", fmt.Errorf("read swap: %w", err)
		}
		if err := w.mayCancel(c.email, now); err != nil {
			return "", err
		}
		if w.State == SwapCancelled {
			return w.ID, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE shift_swaps SET cancelled_by = $2, cancelled_at = $3 WHERE id = $1`, w.ID, by.UserID, now); err != nil {
			return "", fmt.Errorf("record the cancellation: %w", err)
		}
		// Neither side has a shift on record, so there is none to close.
		if _, err := tx.Exec(ctx, `UPDATE schedule_overrides SET cancelled_at = $2 WHERE swap_id = $1 AND cancelled_at IS NULL`, w.ID, now); err != nil {
			return "", fmt.Errorf("remove the overrides of the swap: %w", err)
		}
		changed = true
		return w.ID, nil
	})
	return w, changed && err == nil, err
}

// swapContext is what every change of a swap needs to know.
type swapContext struct {
	// now is the time once the lock was held: what waited for it may have
	// waited past the beginning of a shift.
	now        time.Time
	scheduleID string
	// email is the address of whoever acts, and empty for a token.
	email   string
	members []string
}

// changeSwap runs change while no other change of the schedule's swaps and
// overrides can, and returns the swap whose identifier it returned.
func (s *Store) changeSwap(ctx context.Context, scheduleName string, by access.Principal, change func(context.Context, pgx.Tx, swapContext) (string, error)) (Swap, error) {
	var out Swap
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var c swapContext
		var err error
		if c.scheduleID, err = lockSchedule(ctx, tx, scheduleName); err != nil {
			return err
		}
		c.now = s.now()
		if c.email, err = emailOf(ctx, tx, by.UserID); err != nil {
			return err
		}
		if c.members, err = rotationMembers(ctx, tx, c.scheduleID); err != nil {
			return err
		}
		id, err := change(ctx, tx, c)
		if err != nil {
			return err
		}
		w, err := scanSwap(tx.QueryRow(ctx, swapQuery+`WHERE w.id = $1`, id), c.now)
		if err != nil {
			return fmt.Errorf("read swap: %w", err)
		}
		out = w.describeFor(c.email, c.members, c.now)
		return nil
	})
	return out, err
}

// lockSwap reads a swap and keeps it from changing until the transaction
// ends. offeredBy is the identifier of the user who offered it.
func lockSwap(ctx context.Context, tx pgx.Tx, scheduleID, id string, now time.Time) (w Swap, offeredBy string, err error) {
	err = tx.QueryRow(ctx, `SELECT offered_by::text FROM shift_swaps WHERE id = $1 AND schedule_id = $2 FOR UPDATE`, id, scheduleID).Scan(&offeredBy)
	if errors.Is(err, pgx.ErrNoRows) || notUUID(err) {
		return Swap{}, "", ErrSwapNotFound
	}
	if err != nil {
		return Swap{}, "", fmt.Errorf("read swap: %w", err)
	}
	if w, err = scanSwap(tx.QueryRow(ctx, swapQuery+`WHERE w.id = $1`, id), now); err != nil {
		return Swap{}, "", fmt.Errorf("read swap: %w", err)
	}
	return w, offeredBy, nil
}

// Swaps lists the swaps of a schedule as they are for by, by start. Without
// past, only the offers that can be accepted and the accepted swaps that are
// not over are listed.
func (s *Store) Swaps(ctx context.Context, scheduleName string, past bool, by access.Principal) ([]Swap, error) {
	now := s.now()
	scheduleID, err := findSchedule(ctx, s.db, scheduleName)
	if err != nil {
		return nil, err
	}
	email, err := emailOf(ctx, s.db, by.UserID)
	if err != nil {
		return nil, err
	}
	members, err := rotationMembers(ctx, s.db, scheduleID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, swapQuery+`
		WHERE w.schedule_id = $1 AND ($2 OR (w.cancelled_at IS NULL AND CASE WHEN w.accepted_at IS NULL THEN w.starts_at > $3
			ELSE EXISTS (SELECT 1 FROM schedule_overrides o WHERE o.swap_id = w.id AND o.cancelled_at IS NULL AND o.ends_at > $3) END))
		ORDER BY w.starts_at, w.id LIMIT $4`, scheduleID, past, now, maxListedSwaps)
	if err != nil {
		return nil, fmt.Errorf("list swaps: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Swap, error) {
		w, err := scanSwap(r, now)
		return w.describeFor(email, members, now), err
	})
}
