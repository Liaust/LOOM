package health

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"sort"
	"time"
)

const freshnessCheckpoint = time.Minute

type serviceKey struct{ box, service, check string }

type cachedServiceItem struct {
	item       ServiceItem
	checkpoint time.Time
}

// ServiceReports is the single local writer for this node. Its cache only
// holds observed keys. The database keeps the last saved value and transitions.
type ServiceReports struct {
	db    *sql.DB
	node  string
	now   func() time.Time
	gate  chan struct{}
	cache map[serviceKey]cachedServiceItem
}

func NewServiceReports(db *sql.DB, node string) *ServiceReports {
	return &ServiceReports{db: db, node: node, now: time.Now, gate: make(chan struct{}, 1), cache: map[serviceKey]cachedServiceItem{}}
}

func (s *ServiceReports) lock(ctx context.Context) error {
	select {
	case s.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-s.gate
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *ServiceReports) Record(ctx context.Context, source ServiceSource, report ServiceObservation) error {
	if !source.Valid() || source.Service != report.Service {
		return ErrInvalidServiceReport
	}
	report, err := report.normalized(s.now())
	if err != nil {
		return err
	}
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer func() { <-s.gate }()

	key := serviceKey{source.BoxID, report.Service, report.Check}
	previous, known := s.cache[key]
	if !known {
		var raw []byte
		err := s.db.QueryRowContext(ctx, `SELECT item FROM service_health_current
			WHERE node=$1 AND box_id=$2 AND service=$3 AND check_key=$4`, s.node, key.box, key.service, key.check).Scan(&raw)
		switch {
		case err == nil:
			if err := json.Unmarshal(raw, &previous.item); err != nil {
				return err
			}
			previous.checkpoint = s.now()
			s.cache[key] = previous
			known = true
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
	}
	if known && !report.ObservedAt.After(previous.item.ObservedAt) {
		return nil
	}
	if known && previous.item.State == "retired" {
		return ErrServiceRetired
	}
	report.Metrics, report.Units = maps.Clone(report.Metrics), maps.Clone(report.Units)
	item := ServiceItem{ServiceObservation: report, Node: s.node, BoxID: key.box,
		ChangedAt: previous.item.ChangedAt, Recovered: previous.item.Recovered}
	changed := !known || report.State != previous.item.State
	if changed {
		item.ChangedAt = report.ObservedAt
		item.Recovered = report.State == "healthy" && (previous.item.State == "degraded" || previous.item.State == "failed")
	}
	now := s.now()
	if changed || now.Sub(previous.checkpoint) >= freshnessCheckpoint {
		if err := s.save(ctx, key, item, known, changed); err != nil {
			return err
		}
		previous.checkpoint = now
	}
	s.cache[key] = cachedServiceItem{item: item, checkpoint: previous.checkpoint}
	return nil
}

func (s *ServiceReports) save(ctx context.Context, key serviceKey, item ServiceItem, known, changed bool) error {
	payload, err := json.Marshal(item)
	if err != nil {
		return err
	}
	if !changed {
		_, err := s.db.ExecContext(ctx, `UPDATE service_health_current SET item=$5
			WHERE node=$1 AND box_id=$2 AND service=$3 AND check_key=$4`, s.node, key.box, key.service, key.check, payload)
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !known {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM service_health_current WHERE node=$1`, s.node).Scan(&count); err != nil {
			return err
		}
		// Leave two slots for the in-process package and upload checks.
		if count >= maxChecks || (key.service != "protection" && count >= maxChecks-2) {
			return ErrServiceCapacity
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO service_health_current (node,box_id,service,check_key,item)
		VALUES ($1,$2,$3,$4,$5) ON CONFLICT (node,box_id,service,check_key) DO UPDATE SET item=EXCLUDED.item`,
		s.node, key.box, key.service, key.check, payload); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO service_health_transitions (node,box_id,service,check_key,item)
		VALUES ($1,$2,$3,$4,$5)`, s.node, key.box, key.service, key.check, payload); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM service_health_transitions WHERE node=$1 AND box_id=$2 AND service=$3 AND check_key=$4
		AND sequence < (SELECT sequence FROM service_health_transitions WHERE node=$1 AND box_id=$2 AND service=$3 AND check_key=$4
		ORDER BY sequence DESC OFFSET $5 LIMIT 1)`, s.node, key.box, key.service, key.check, maxTransitions-1); err != nil {
		return err
	}
	return tx.Commit()
}

// Query selects one authorized scope before applying filters, ordering and the
// result bound. An empty box denotes the host scope, never all Boxes.
// In-process owner observations replace cached host items for current reads.
func (s *ServiceReports) Query(ctx context.Context, box string, q ServiceQuery, owner ...ServiceObservation) (ServiceResults, error) {
	q, err := q.Normalize()
	if err != nil {
		return ServiceResults{}, err
	}
	if err := s.lock(ctx); err != nil {
		return ServiceResults{}, err
	}
	defer func() { <-s.gate }()

	sqlQuery := `SELECT item FROM service_health_current WHERE node=$1 AND box_id=$2
		AND ($3='' OR service=$3) AND ($4='' OR check_key=$4) LIMIT $5`
	bound := maxChecks
	if q.History {
		sqlQuery = `SELECT item FROM service_health_transitions WHERE node=$1 AND box_id=$2
			AND service=$3 AND check_key=$4 ORDER BY sequence DESC LIMIT $5`
		bound = maxTransitions
	}
	rows, err := s.db.QueryContext(ctx, sqlQuery, s.node, box, q.Service, q.Check, bound)
	if err != nil {
		return ServiceResults{}, err
	}
	defer rows.Close()
	result := ServiceResults{Items: []ServiceItem{}}
	now := s.now()
	current := make(map[serviceKey]ServiceObservation, len(owner))
	if !q.History && box == "" {
		for _, observation := range owner {
			current[serviceKey{box, observation.Service, observation.Check}] = observation
		}
	}
	appendCurrent := func(item ServiceItem) {
		if q.matches(item) {
			item = item.freshAt(now)
			item.Metrics, item.Units = maps.Clone(item.Metrics), maps.Clone(item.Units)
			if item.ValidUntil != nil {
				until := *item.ValidUntil
				item.ValidUntil = &until
			}
			result.Items = append(result.Items, item)
		}
	}
	for rows.Next() {
		var raw []byte
		var item ServiceItem
		if err := rows.Scan(&raw); err != nil {
			return ServiceResults{}, err
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return ServiceResults{}, err
		}
		if !q.History {
			key := serviceKey{box, item.Service, item.Check}
			if cached, ok := s.cache[key]; ok {
				item = cached.item
			}
			if observation, ok := current[key]; ok {
				if observation.State != item.State || observation.Summary != item.Summary {
					item.ChangedAt = observation.ObservedAt
					item.Recovered = observation.State == "healthy" && (item.State == "degraded" || item.State == "failed")
				}
				item.ServiceObservation = observation
				delete(current, key)
			}
		}
		appendCurrent(item)
	}
	if err := rows.Err(); err != nil {
		return ServiceResults{}, err
	}
	for _, observation := range current {
		if (q.Service == "" || q.Service == observation.Service) && (q.Check == "" || q.Check == observation.Check) {
			appendCurrent(ServiceItem{ServiceObservation: observation, Node: s.node, ChangedAt: observation.ObservedAt})
		}
	}
	sort.Slice(result.Items, func(a, b int) bool {
		x, y := result.Items[a], result.Items[b]
		if !x.ObservedAt.Equal(y.ObservedAt) {
			return x.ObservedAt.After(y.ObservedAt)
		}
		if x.Service != y.Service {
			return x.Service < y.Service
		}
		return x.Check < y.Check
	})
	if len(result.Items) > q.Limit {
		result.Items, result.More = result.Items[:q.Limit], true
	}
	return result, nil
}
