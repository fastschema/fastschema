package authservice

import (
	"context"
	"fmt"
	"sync"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/google/uuid"
)

const (
	apiKeyUseInterval     = 5 * time.Minute
	apiKeyUseTimeout      = 10 * time.Second
	apiKeyUseStopTimeout  = 5 * time.Second
	maxAPIKeyIPLength     = 64
	maxRecordedAPIKeyUses = maxAPIKeys + 1000
)

type apiKeyUse struct {
	id  uuid.UUID
	ip  string
	at  time.Time
	log logger.Logger
}

// apiKeyUses writes when keys were used. Requests do not wait for it, and all writes
// use a single connection.
type apiKeyUses struct {
	save func(ctx context.Context, use apiKeyUse) error

	mu       sync.Mutex
	recorded map[uuid.UUID]time.Time // also if it could not be written
	pending  []apiKeyUse
	running  bool
	stopped  bool
	worker   sync.WaitGroup
	cancel   context.CancelFunc
}

// record writes the use of a key, unless there was another one shortly before.
func (u *apiKeyUses) record(key apiKeyState, ip string, log logger.Logger) {
	now := time.Now()
	if now.Sub(key.lastUsed) < apiKeyUseInterval {
		return
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.stopped || now.Sub(u.recorded[key.id]) < apiKeyUseInterval {
		return
	}

	if len(u.recorded) >= maxRecordedAPIKeyUses {
		for id, at := range u.recorded {
			if now.Sub(at) >= apiKeyUseInterval {
				delete(u.recorded, id)
			}
		}
	}
	if u.recorded == nil {
		u.recorded = map[uuid.UUID]time.Time{}
	}
	u.recorded[key.id] = now
	u.pending = append(u.pending, apiKeyUse{
		id: key.id, ip: ip[:min(len(ip), maxAPIKeyIPLength)], at: now.UTC().Truncate(time.Second), log: log,
	})

	if !u.running {
		var ctx context.Context
		ctx, u.cancel = context.WithCancel(context.Background())
		u.running = true
		u.worker.Go(func() { u.write(ctx) })
	}
}

func (u *apiKeyUses) write(ctx context.Context) {
	for {
		u.mu.Lock()
		if len(u.pending) == 0 {
			u.running, u.pending = false, nil
			u.cancel()
			u.mu.Unlock()
			return
		}
		use := u.pending[0]
		u.pending = u.pending[1:]
		u.mu.Unlock()

		if err := u.saveSafely(ctx, use); err != nil {
			use.log.Warn(fmt.Sprintf("failed to store the last use of an API key: %v", err))
		}
	}
}

// saveSafely also returns the panic of a database hook, which would end the app here.
func (u *apiKeyUses) saveSafely(ctx context.Context, use apiKeyUse) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, apiKeyUseTimeout)
	defer cancel()

	return u.save(ctx, use)
}

// forget lets the next use of the keys be written.
func (u *apiKeyUses) forget(ids ...uuid.UUID) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, id := range ids {
		delete(u.recorded, id)
	}
}

func (u *apiKeyUses) stop() {
	u.mu.Lock()
	u.stopped = true
	if u.running {
		timer := time.AfterFunc(apiKeyUseStopTimeout, u.cancel)
		defer timer.Stop()
	}
	u.mu.Unlock()

	u.worker.Wait()
}

// StopAPIKeyUses waits until the last uses of API keys are stored. It must be called
// before the database is closed.
func (as *AuthService) StopAPIKeyUses() {
	as.apiKeyUses.stop()
}

// saveAPIKeyUse does not use the model, because its hooks are for changes that people
// want to know of, such as those in the audit log.
func (as *AuthService) saveAPIKeyUse(ctx context.Context, use apiKeyUse) error {
	client := as.DB()
	query, args := sql.Dialect(client.Dialect()).Update(fs.APIKeyTable).
		Set("last_used_at", use.at).
		Set("last_used_ip", use.ip).
		Where(sql.EQ("id", use.id)).
		Query()
	_, err := client.Exec(ctx, query, args...)

	return err
}
