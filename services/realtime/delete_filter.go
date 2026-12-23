package realtimeservice

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
)

// filterMatches contains the IDs of the deleted records that match a filter.
type filterMatches map[string]map[string]bool

// maxDeleteDuration is how long the matches of a delete wait for its end.
const maxDeleteDuration = 10 * time.Minute

type pendingDelete struct {
	matches filterMatches
	since   time.Time
}

// pendingDeletes holds the matches between the start and the end of a delete. The
// hooks of a delete get the same pointer to its predicates.
type pendingDeletes struct {
	mu      sync.Mutex
	entries map[*[]*db.Predicate]pendingDelete
}

func (pd *pendingDeletes) add(key *[]*db.Predicate, matches filterMatches) {
	pd.mu.Lock()
	defer pd.mu.Unlock()
	for key, entry := range pd.entries {
		if time.Since(entry.since) > maxDeleteDuration {
			delete(pd.entries, key) // The delete failed.
		}
	}

	if pd.entries == nil {
		pd.entries = map[*[]*db.Predicate]pendingDelete{}
	}
	pd.entries[key] = pendingDelete{matches: matches, since: time.Now()}
}

func (pd *pendingDeletes) take(key *[]*db.Predicate) filterMatches {
	pd.mu.Lock()
	defer pd.mu.Unlock()
	entry := pd.entries[key]
	delete(pd.entries, key)

	return entry.matches
}

// deleteFilters returns the filters of the clients that wait for deleted records.
func (rs *RealtimeService) deleteFilters(schemaName string) map[string]*WSContentSerializer {
	filters := map[string]*WSContentSerializer{}
	for _, topic := range rs.topics.Keys() {
		clients, ok := rs.topics.Load(topic)
		if !ok {
			continue
		}

		for _, client := range clients.Keys() {
			value, _ := clients.Load(client)
			serializer, ok := value.(*WSContentSerializer)
			if !ok || serializer.filter == "" || serializer.schema.Name != schemaName {
				continue
			}

			if serializer.event == WSContentEventDelete || serializer.event == WSContentEventAll {
				filters[serializer.filter] = serializer
			}
		}
	}

	return filters
}

// ContentPreDeleteHook finds out which of the records match the filters of the
// clients. After the delete, the database can not tell it anymore.
func (rs *RealtimeService) ContentPreDeleteHook(
	ctx context.Context,
	s *schema.Schema,
	predicates *[]*db.Predicate,
) error {
	filters := rs.deleteFilters(s.Name)
	if len(filters) == 0 {
		return nil
	}

	matches := filterMatches{}
	for filter, serializer := range filters {
		var records []*entity.Entity
		find := func(client db.Client) (err error) {
			records, err = db.Builder[*entity.Entity](client, s.Name).
				Where(*predicates...).
				Where(serializer.predicates...).
				Select(s.PrimaryKeyName()).
				Get(ctx)
			if db.IsNotFound(err) {
				return nil
			}

			return err
		}

		var err error
		if tx := db.TxFromContext(ctx); tx != nil {
			// A failed query must not end the transaction of the delete.
			err = db.WithTx(tx, ctx, find)
		} else {
			err = find(rs.DB())
		}
		if err != nil {
			// The clients get no event, but the record must be deleted.
			rs.Logger().Errorf("realtime.content: filter deleted records: %v", err)
			continue
		}

		matches[filter] = make(map[string]bool, len(records))
		for _, record := range records {
			matches[filter][fmt.Sprint(record.ID())] = true
		}
	}

	rs.deletes.add(predicates, matches)
	return nil
}
