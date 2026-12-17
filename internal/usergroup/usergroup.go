// Package usergroup keeps Slack user groups, such as @db-oncall, pointing at
// whoever is on call for the schedules that name them. See
// docs/slack-user-groups.md.
package usergroup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/thanoslabs/beacon/internal/identity"
	"github.com/thanoslabs/beacon/internal/metrics"
	"github.com/thanoslabs/beacon/internal/notify"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/schedule"
)

const (
	// DefaultPollInterval is how often a process compares the groups with
	// who is on call, and so how long after a handoff a group follows.
	DefaultPollInterval = 5 * time.Second
	// updateTimeout bounds one request to Slack, and claimFor is how long a
	// replica keeps a group to itself. It is much longer, so that a request
	// that is still under way cannot undo what another replica set.
	updateTimeout = 20 * time.Second
	claimFor      = 2 * time.Minute
	// recordTimeout bounds writing down what came of a request, so that a
	// database that hangs holds up neither the other groups nor a shutdown.
	recordTimeout = 10 * time.Second
	// An update that failed is tried again after minWait, then twice as
	// long each time, up to maxWait. One that a retry cannot fix, such as a
	// missing scope, waits permanentWait: somebody has to change something
	// in Slack first.
	minWait       = 10 * time.Second
	maxWait       = 5 * time.Minute
	permanentWait = 10 * time.Minute
	// confirmAfter is how long after a success the members are sent once
	// more, when an earlier request may still be on its way.
	confirmAfter = 2 * time.Minute
)

// Values of the result label.
const (
	resultSuccess = "success"
	resultFailure = "failure"
	resultNobody  = "nobody"
)

// Client changes user groups. *slack.Client is one.
type Client interface {
	// SetUserGroup makes the users the only members of a group. An error
	// must not contain a credential.
	SetUserGroup(ctx context.Context, groupID string, userIDs []string) error
}

// Group is a user group as the configuration asks for it.
type Group struct {
	// IntegrationID and Integration are the Slack integration, and ID the
	// identifier of the group in that workspace.
	IntegrationID string
	Integration   string
	ID            string
	// ScheduleIDs are the schedules that name the group. Whoever is on call
	// for any of them is a member.
	ScheduleIDs []string
	Client      Client
}

// Syncer keeps the groups up to date.
type Syncer struct {
	db         *pgxpool.Pool
	logger     *slog.Logger
	schedules  *schedule.Store
	identities *identity.Store
	now        func() time.Time
	updates    *prometheus.CounterVec
	// groups follow the configuration.
	groups atomic.Pointer[[]Group]
}

// New returns a syncer of no groups, until Apply is called.
func New(db *pgxpool.Pool, logger *slog.Logger, schedules *schedule.Store, identities *identity.Store) *Syncer {
	s := &Syncer{db: db, logger: logger, schedules: schedules, identities: identities, now: time.Now, updates: metrics.NewCounterVec(metrics.SlackUserGroupUpdates)}
	s.groups.Store(&[]Group{})
	return s
}

// SetClock replaces the clock, so tests can move time.
func (s *Syncer) SetClock(now func() time.Time) { s.now = now }

// RegisterMetrics registers the metrics of the syncer on reg.
func (s *Syncer) RegisterMetrics(reg prometheus.Registerer) { reg.MustRegister(s.updates) }

// Apply makes the groups those of the configuration. A group that the
// configuration no longer names is forgotten, and stays in Slack as it is.
// An update that had failed is tried again at once: the configuration may be
// what was wrong. It is safe while Run runs.
func (s *Syncer) Apply(ctx context.Context, groups []Group) error {
	integrationIDs, groupIDs := make([]string, 0, len(groups)), make([]string, 0, len(groups))
	for _, g := range groups {
		integrationIDs, groupIDs = append(integrationIDs, g.IntegrationID), append(groupIDs, g.ID)
		for _, result := range []string{resultSuccess, resultFailure, resultNobody} {
			s.updates.WithLabelValues(g.Integration, result)
		}
	}
	err := postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		// Replicas that start together take turns.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('slack_user_groups', 0))`); err != nil {
			return err
		}
		const named = `SELECT i::uuid, g FROM unnest($1::text[], $2::text[]) AS n (i, g)`
		if _, err := tx.Exec(ctx, `DELETE FROM slack_user_groups WHERE (integration_id, group_id) NOT IN (`+named+`)`, integrationIDs, groupIDs); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO slack_user_groups (integration_id, group_id, next_attempt_at) SELECT n.i, n.g, $3 FROM (`+named+`) AS n (i, g)
			ON CONFLICT (integration_id, group_id) DO UPDATE SET next_attempt_at = EXCLUDED.next_attempt_at WHERE slack_user_groups.attempts > 0`,
			integrationIDs, groupIDs, s.now())
		return err
	})
	if err != nil {
		return fmt.Errorf("store the Slack user groups: %w", err)
	}
	s.groups.Store(&groups)
	return nil
}

// Run keeps the groups up to date until ctx is cancelled. Several replicas
// may run it at once.
func (s *Syncer) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := s.Sync(ctx); err != nil && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "keep the Slack user groups up to date", slog.Any("error", err))
		}
	}
}

// Sync compares every group with who is on call, and changes those that
// differ. What Slack refuses is no error of this function: it is logged,
// counted and tried again later.
func (s *Syncer) Sync(ctx context.Context) error {
	var errs []error
	for _, g := range *s.groups.Load() {
		if ctx.Err() != nil {
			break
		}
		if err := s.sync(ctx, g); err != nil {
			errs = append(errs, fmt.Errorf("user group %s: %w", g.ID, err))
		}
	}
	return errors.Join(errs...)
}

// claim is the right to change a group until a moment, and what to change
// it to.
type claim struct {
	until    time.Time
	members  []string
	attempts int
}

func (s *Syncer) sync(ctx context.Context, g Group) error {
	c, err := s.claim(ctx, g)
	if err != nil || c == nil {
		return err
	}
	// An update that has begun is finished at shutdown.
	ctx = context.WithoutCancel(ctx)
	if !s.now().Add(updateTimeout).Before(c.until) {
		// This process stalled since it took the claim. Another replica may
		// hold the group by now and know better who is on call.
		s.logger.WarnContext(ctx, "the claim on the Slack user group ran out before Slack was asked; it is claimed again",
			slog.String("integration", g.Integration), slog.String("user_group", g.ID))
		return nil
	}
	updateCtx, cancel := context.WithTimeout(ctx, updateTimeout)
	updateErr := g.Client.SetUserGroup(updateCtx, g.ID, c.members)
	cancel()
	return s.record(ctx, g, *c, updateErr)
}

// claim decides whether a group has to change, and if so keeps the other
// replicas away from it. It returns nil when there is nothing to do.
func (s *Syncer) claim(ctx context.Context, g Group) (*claim, error) {
	now := s.now()
	var out *claim
	err := postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		out = nil
		var (
			current, refused []string
			said             string
			attempts         int
			waits, confirm   bool
		)
		err := tx.QueryRow(ctx, `SELECT members, refused, skipped, attempts, next_attempt_at > $3, COALESCE(confirm_at <= $3, false) FROM slack_user_groups
			WHERE integration_id = $1 AND group_id = $2 AND (next_attempt_at <= $3 OR refused IS NOT NULL) AND (claimed_until IS NULL OR claimed_until <= $3)
			FOR UPDATE SKIP LOCKED`, g.IntegrationID, g.ID, now).Scan(&current, &refused, &said, &attempts, &waits, &confirm)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the user group: %w", err)
		}
		// Who is on call is read once the row is held, so that a replica
		// that comes after another never acts on an older answer.
		members, skipped, err := s.onCall(ctx, tx, g)
		if err != nil {
			return err
		}
		if skipped != said {
			if _, err := tx.Exec(ctx, `UPDATE slack_user_groups SET skipped = $3 WHERE integration_id = $1 AND group_id = $2`, g.IntegrationID, g.ID, skipped); err != nil {
				return fmt.Errorf("record who was skipped: %w", err)
			}
			if skipped != "" {
				postgres.AfterCommit(ctx, func() { s.reportSkipped(ctx, g, said, skipped) })
			}
		}
		// Slack allows no empty group, and the last person on call is a
		// better answer than none.
		if len(members) == 0 || (slices.Equal(members, current) && !confirm) {
			return nil
		}
		// Slack refused these very people, and it is not time to ask again.
		if waits && slices.Equal(members, refused) {
			return nil
		}
		if waits {
			attempts = 0
		}
		c := claim{until: now.Add(claimFor).Truncate(time.Microsecond), members: members, attempts: attempts + 1}
		// Until Slack has confirmed the change, nobody knows who is in the
		// group: a request that seemed to fail may have been carried out. An
		// extra send that was still to come is owed for the new members too.
		if _, err := tx.Exec(ctx, `UPDATE slack_user_groups SET members = NULL, refused = NULL, unsure = unsure OR COALESCE(confirm_at > $5, false), confirm_at = NULL, claimed_until = $3, attempts = $4
			WHERE integration_id = $1 AND group_id = $2`,
			g.IntegrationID, g.ID, c.until, c.attempts, now); err != nil {
			return fmt.Errorf("claim the user group: %w", err)
		}
		out = &c
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// nobody is what skipped begins with when nobody can be put into the group,
// before the addresses of those who are on call and were left out. It cannot
// be part of an address.
const nobody = " "

// onCall returns the Slack accounts of whoever is on call for the schedules
// of a group, sorted, and what to remember of those who have none.
func (s *Syncer) onCall(ctx context.Context, tx pgx.Tx, g Group) (members []string, skipped string, err error) {
	var unlinked []string
	for _, id := range g.ScheduleIDs {
		on, err := s.schedules.OnCall(ctx, tx, id)
		if errors.Is(err, schedule.ErrNotFound) || (err == nil && on.UserID == "") {
			continue
		}
		if err != nil {
			return nil, "", fmt.Errorf("find who is on call: %w", err)
		}
		account, found, err := s.identities.Address(ctx, tx, g.IntegrationID, on.UserID)
		if err != nil {
			return nil, "", err
		}
		if found {
			members = append(members, account)
		} else {
			unlinked = append(unlinked, on.Email)
		}
	}
	slices.Sort(members)
	slices.Sort(unlinked)
	members, unlinked = slices.Compact(members), slices.Compact(unlinked)
	skipped = strings.Join(unlinked, ",")
	if len(members) == 0 {
		skipped = nobody + skipped
	}
	return members, skipped, nil
}

// reportSkipped says who was left out, unless it said so before, and that
// nobody is left when that is so.
func (s *Syncer) reportSkipped(ctx context.Context, g Group, said, skipped string) {
	log := s.logger.With(slog.String("integration", g.Integration), slog.String("user_group", g.ID))
	left, none := strings.CutPrefix(skipped, nobody)
	if left != "" && left != strings.TrimPrefix(said, nobody) {
		for user := range strings.SplitSeq(left, ",") {
			log.WarnContext(ctx, "the person on call has no linked Slack account and is left out of the user group", slog.String("user", user))
		}
	}
	if none {
		s.updates.WithLabelValues(g.Integration, resultNobody).Inc()
		log.WarnContext(ctx, "the Slack user group is left as it is: nobody who is on call can be put into it")
	}
}

// record settles a claim.
func (s *Syncer) record(ctx context.Context, g Group, c claim, updateErr error) error {
	now := s.now()
	log := s.logger.With(slog.String("integration", g.Integration), slog.String("user_group", g.ID))
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	const mine = ` WHERE integration_id = $1 AND group_id = $2 AND claimed_until = $3`
	var (
		tag pgconn.CommandTag
		err error
	)
	if updateErr == nil {
		tag, err = s.db.Exec(ctx, `UPDATE slack_user_groups SET members = $4, claimed_until = NULL, attempts = 0, next_attempt_at = $5, synced_at = $5, last_error = NULL,
			confirm_at = CASE WHEN unsure THEN $6::timestamptz END, unsure = false`+mine,
			g.IntegrationID, g.ID, c.until, c.members, now, now.Add(confirmAfter))
		if err == nil && tag.RowsAffected() > 0 {
			s.updates.WithLabelValues(g.Integration, resultSuccess).Inc()
			log.InfoContext(ctx, "Slack user group updated", slog.Any("members", c.members))
		}
	} else {
		permanent, wait := notify.Classify(updateErr)
		// Slack said no, or not now. Anything else, such as a timeout, may
		// have been carried out or may still be.
		unknown := !permanent && wait == 0
		if permanent {
			wait = permanentWait
		} else {
			wait = max(wait, min(minWait<<min(c.attempts-1, 10), maxWait))
		}
		s.updates.WithLabelValues(g.Integration, resultFailure).Inc()
		log.ErrorContext(ctx, "the Slack user group could not be updated; it is tried again", slog.Any("error", updateErr), slog.Int("attempt", c.attempts), slog.Duration("in", wait))
		var refused []string
		var about interface{ RefusesUsers() bool }
		if errors.As(updateErr, &about) && about.RefusesUsers() {
			refused = c.members
		}
		tag, err = s.db.Exec(ctx, `UPDATE slack_user_groups SET claimed_until = NULL, next_attempt_at = $4, last_error = $5, refused = $6, unsure = unsure OR $7`+mine,
			g.IntegrationID, g.ID, c.until, now.Add(wait), updateErr.Error(), refused, unknown)
	}
	if err != nil {
		return fmt.Errorf("record the update of the user group: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	// The answer came after the claim had run out, so this request may have
	// undone what another replica set since. The group is sent again.
	log.WarnContext(ctx, "the answer about the Slack user group came too late to count; the group is set again")
	if _, err := s.db.Exec(ctx, `UPDATE slack_user_groups SET members = NULL, unsure = true WHERE integration_id = $1 AND group_id = $2`, g.IntegrationID, g.ID); err != nil {
		return fmt.Errorf("record a late update of the user group: %w", err)
	}
	return nil
}
