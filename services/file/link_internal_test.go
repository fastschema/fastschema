package file

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestLinker(t testing.TB, key string, lifetime time.Duration) (*linker, *time.Time) {
	links, err := newLinker(key, "http://localhost:8000/api/file/content", lifetime)
	require.NoError(t, err)
	now := time.Unix(1_800_000_000, 0)
	links.now = func() time.Time { return now }
	return links, &now
}

func checkLink(t *testing.T, links *linker, link string) (uuid.UUID, time.Duration, bool) {
	t.Helper()
	parsed, err := url.Parse(link)
	require.NoError(t, err)
	query := parsed.Query()
	return links.check(parsed.Path[len("/api/file/content/"):], query.Get("expires"), query.Get("download"), query.Get("signature"))
}

func TestLinkLifetime(t *testing.T) {
	id := uuid.MustParse("0198c0de-0000-7000-8000-000000000001")
	for _, lifetime := range []time.Duration{time.Second, 3 * time.Second, time.Minute, 10 * time.Minute, 7 * 24 * time.Hour} {
		links, now := newTestLinker(t, "key", lifetime)
		different := map[string]bool{}
		start := *now
		for i := range 40 {
			*now = start.Add(lifetime * time.Duration(i) / 40)
			link := links.link(id, false)
			different[link] = true
			got, left, ok := checkLink(t, links, link)
			// A second is lost because the time in a link has no fractions.
			require.True(t, ok || lifetime <= time.Second, lifetime)
			if ok {
				assert.Equal(t, id, got)
			}
			assert.LessOrEqual(t, left, lifetime)
			assert.Greater(t, left, lifetime*3/4-2*time.Second)

			made := *now
			*now = made.Add(left)
			_, _, ok = checkLink(t, links, link)
			assert.False(t, ok, "the link must have expired")
		}
		if lifetime >= time.Minute {
			assert.LessOrEqual(t, len(different), 5, "the links are equal for a while")
		}
	}
}

func TestLinkSignature(t *testing.T) {
	links, _ := newTestLinker(t, "key", time.Minute)
	other, _ := newTestLinker(t, "other key", time.Minute)
	id := uuid.MustParse("0198c0de-0000-7000-8000-00000000000a")

	_, _, ok := checkLink(t, other, links.link(id, false))
	assert.False(t, ok, "the key of another app")

	// The key of the app signs access tokens, so its signature must not open a file.
	expires := links.now().Add(time.Second).Unix()
	mac := hmac.New(sha256.New, []byte("key"))
	fmt.Fprintf(mac, "%s\n%d\nview", id, expires)
	_, _, ok = links.check(id.String(), fmt.Sprint(expires), "", base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
	assert.False(t, ok)

	// Only the form that the app writes is valid.
	signature := links.sign(id, expires, false)
	for _, raw := range []string{"0198C0DE-0000-7000-8000-00000000000A", "{" + id.String() + "}", "urn:uuid:" + id.String(), ""} {
		_, _, ok = links.check(raw, fmt.Sprint(expires), "", signature)
		assert.False(t, ok, raw)
	}
	for _, raw := range []string{fmt.Sprintf("+%d", expires), fmt.Sprintf("%d ", expires), "9223372036854775808", "-1"} {
		_, _, ok = links.check(id.String(), raw, "", signature)
		assert.False(t, ok, raw)
	}

	// Who may only save a file must not get it shown as a page of the app.
	view, download := links.link(id, false), links.link(id, true)
	for link, want := range map[string]bool{
		view: true, view + "&download=1": true, view + "&download=0": false, download: true,
	} {
		_, _, ok = checkLink(t, links, link)
		assert.Equal(t, want, ok, link)
	}
	_, _, ok = links.check(id.String(), fmt.Sprint(expires), "", links.sign(id, expires, true))
	assert.False(t, ok)
}

func TestLinksNeedAKey(t *testing.T) {
	_, err := newLinker("", "", time.Minute)
	require.Error(t, err)
}

func BenchmarkLink(b *testing.B) {
	links, _ := newTestLinker(b, "key", time.Minute)
	id := uuid.New()
	for b.Loop() {
		_ = links.link(id, false)
	}
}
