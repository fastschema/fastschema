package apikey_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/pkg/apikey"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewKey(t *testing.T) {
	ids, texts := map[string]bool{}, map[string]bool{}
	for range 1000 {
		text, key := apikey.New()
		require.Regexp(t, `^fsk_[a-z2-7]{12}_[A-Za-z0-9_-]{43}$`, text)
		require.True(t, apikey.Is(text))
		parsed, ok := apikey.Parse(text)
		require.True(t, ok)
		require.Equal(t, key, parsed)
		ids[key.ID], texts[text] = true, true
	}
	assert.Len(t, ids, 1000)
	assert.Len(t, texts, 1000)

	text, key := apikey.New()
	sum := sha256.Sum256([]byte(text))
	assert.Equal(t, hex.EncodeToString(sum[:]), key.Hash)
	assert.Equal(t, text[4:16], key.ID)
}

func TestParseRefusesOtherTexts(t *testing.T) {
	text, _ := apikey.New()
	for _, other := range []string{
		"", "fsk_", "fsk", text[1:], text + "A", text[:len(text)-1], " " + text, text + "\n",
		"FSK_" + text[4:], strings.ToUpper(text[:16]) + text[16:],
		text[:16] + "-" + text[17:],   // no separator
		text[:10] + "_" + text[11:],   // a separator that comes too early
		text[:5] + "1" + text[6:],     // not in the alphabet of an ID
		text[:len(text)-1] + "+",      // not in the alphabet of a secret
		text[:len(text)-2] + "\u00e9", // the same length in bytes
		text[:20] + "\x00" + text[21:],
		"eyJhbGciOiJIUzI1NiJ9.e30." + text[25:], // a token of a login
		strings.Repeat("fsk_", 15), text + text,
		"fsk_" + strings.Repeat("a", 1024*1024),
	} {
		_, ok := apikey.Parse(other)
		assert.False(t, ok, "%.80q", other)
	}
}
