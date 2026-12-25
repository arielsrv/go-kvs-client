package redis_test

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/arielsrv/go-kvs-client/kvs"
	kvsredis "github.com/arielsrv/go-kvs-client/kvs/redis"
)

func TestRemainingTTL(t *testing.T) {
	now := time.Unix(1_000, 300_000_000) // 1000.3s
	tests := []struct {
		name string
		ttl  int64
		want time.Duration
	}{
		{name: "expiration second still live", ttl: 1_000, want: 700 * time.Millisecond},
		{name: "later second", ttl: 1_010, want: 10*time.Second + 700*time.Millisecond},
		{name: "previous second", ttl: 999, want: -300 * time.Millisecond},
		{name: "long ago", ttl: 1, want: -998*time.Second - 300*time.Millisecond},
		{name: "beyond a Duration", ttl: math.MaxInt64, want: time.Duration(math.MaxInt64)},
		{
			name: "just beyond a Duration",
			ttl:  1_000 + int64(math.MaxInt64/time.Second),
			want: time.Duration(math.MaxInt64),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, kvsredis.RemainingTTL(tt.ttl, now))
		})
	}
}

// A TTL never ends before the duration asked for: the truncated expiration
// second is kept whole.
func TestRemainingTTL_NeverEarly(t *testing.T) {
	for _, ms := range []int64{0, 1, 250, 500, 999} {
		now := time.Unix(1_000, ms*int64(time.Millisecond))
		for _, ttl := range []time.Duration{time.Millisecond, 500 * time.Millisecond, time.Second, 20 * time.Second} {
			got := kvsredis.RemainingTTL(now.Add(ttl).Unix(), now)
			require.GreaterOrEqual(t, got, ttl, "now=%v ttl=%v", now, ttl)
			require.LessOrEqual(t, got, ttl+time.Second, "now=%v ttl=%v", now, ttl)
		}
	}
}

// Before, a TTL under a second was dropped on save whenever it ended in the
// current second.
func TestLowLevelClient_SubSecondTTL_IsStored(t *testing.T) {
	client := newClient(t)

	for _, ttl := range []time.Duration{time.Millisecond, 500 * time.Millisecond} {
		key := "sub-second-" + ttl.String()
		require.NoError(t, client.Save(key, kvs.NewItem(key, "v", ttl)))

		got, err := client.Get(key)
		require.NoError(t, err, "ttl %v", ttl)
		require.Equal(t, key, got.Key)
	}

	items := new(kvs.Items)
	items.Add(kvs.NewItem("bulk-sub-second", "v", 500*time.Millisecond))
	require.NoError(t, client.BulkSave(items))
	got, err := client.BulkGet([]string{"bulk-sub-second"})
	require.NoError(t, err)
	require.Equal(t, 1, got.Len())
}

// A far-future expiration, such as math.MaxInt64 used as "never", is stored.
func TestLowLevelClient_FarFutureTTL_IsStored(t *testing.T) {
	client := newClient(t)

	require.NoError(t, client.Save("forever", &kvs.Item{Key: "forever", Value: "v", TTL: math.MaxInt64}))
	got, err := client.Get("forever")
	require.NoError(t, err)
	require.Equal(t, "forever", got.Key)
}
