package auth_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

// Guesses that are sent at the same time must not get more attempts, and a code
// must not work twice.
func TestOTPConcurrentAttempts(t *testing.T) {
	const requests = 20
	config := &testAppConfig{createData: true}
	local := createLocalAuthProvider(config)
	provider := utils.Must(auth.NewOTPAuthProvider(nil, "")).(*auth.OTPProvider)
	otpConfig := func() *fs.OTPConfig { return &fs.OTPConfig{Enabled: true, MaxAttempts: 3} }
	provider.Init(func() db.Client { return config.db }, nil, nil, otpConfig)

	verify := map[fs.SessionType]func(sessionID, otp string) error{
		fs.SessionTypeOTPLogin: func(sessionID, otp string) error {
			_, err := provider.VerifyOTP(newMockContext(), &auth.OTPVerify{SessionID: sessionID, OTP: otp})
			return err
		},
		fs.SessionTypeRecovery: func(sessionID, otp string) error {
			_, err := local.RecoverCheck(newMockContext(), &auth.Confirmation{SessionID: sessionID, OTP: otp})
			return err
		},
	}

	for sessionType, verify := range verify {
		run := func(attempts any, codes func(i int) string) (succeeded int32, stored int) {
			id := utils.Must(uuid.NewV7())
			data := entity.New(id).
				Set("user_id", config.user02ID).
				Set("type", string(sessionType)).
				Set("status", string(fs.SessionStatusPendingOTP)).
				Set("otp_hash", utils.Must(auth.HashOTP("123456"))).
				Set("expires_at", time.Now().Add(time.Hour))
			if attempts != nil {
				data.Set("otp_attempts", attempts)
			}
			utils.Must(db.Builder[*fs.Session](config.db).Create(context.Background(), data))

			var count atomic.Int32
			var wg sync.WaitGroup
			for i := range requests {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if verify(id.String(), codes(i)) == nil {
						count.Add(1)
					}
				}()
			}
			wg.Wait()
			sessions := utils.Must(db.Builder[*fs.Session](config.db).Where(db.EQ("id", id)).Get(context.Background()))
			if len(sessions) == 1 {
				stored = sessions[0].OTPAttempts
			}
			return count.Load(), stored
		}

		t.Run("a code works once/"+string(sessionType), func(t *testing.T) {
			for _, attempts := range []any{nil, 0, 2} {
				succeeded, _ := run(attempts, func(int) string { return "123456" })
				assert.Equal(t, int32(1), succeeded)
			}
		})

		t.Run("wrong codes/"+string(sessionType), func(t *testing.T) {
			succeeded, attempts := run(0, func(int) string { return "000000" })
			assert.Equal(t, int32(0), succeeded)
			assert.LessOrEqual(t, attempts, 3)
			assert.Positive(t, attempts)
		})
	}
}

func newMockContext() fs.Context {
	return &otpMockContext{Context: context.Background(), args: map[string]string{}, headers: map[string]string{}}
}
