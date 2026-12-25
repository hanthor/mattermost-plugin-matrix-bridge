package e2ee

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"maunium.net/go/mautrix/id"
)

// The library's own store ends the process here ("concurrent map writes").
func TestTheStoreCanBeUsedFromSeveralPlacesAtOnce(t *testing.T) {
	ctx := context.Background()
	s, err := NewStore(newMemKV(), nil)
	require.NoError(t, err)
	defer s.Close()

	const user = id.UserID("@a:hs")
	var wg sync.WaitGroup
	for n := range 8 {
		wg.Go(func() {
			for i := range 200 {
				key := id.Ed25519(fmt.Sprintf("key-%d-%d", n, i))
				device := id.DeviceID(fmt.Sprintf("D%d-%d", n, i))
				assert.NoError(t, s.PutSignature(ctx, user, "signed", user, key, "signature"))
				assert.NoError(t, s.PutCrossSigningKey(ctx, user, id.XSUsageMaster, key))
				assert.NoError(t, s.PutDevice(ctx, user, &id.Device{UserID: user, DeviceID: device}))
				signed, err := s.IsKeySignedBy(ctx, user, "signed", user, key)
				assert.NoError(t, err)
				assert.True(t, signed)
				signatures, _ := s.GetSignaturesForKeyBy(ctx, user, "signed", user)
				keys, _ := s.GetCrossSigningKeys(ctx, user)
				devices, _ := s.GetDevices(ctx, user)
				read := 0
				for range signatures {
					read++
				}
				for range keys {
					read++
				}
				for range devices {
					read++
				}
				assert.Positive(t, read)
				if i%100 == 0 {
					assert.NoError(t, s.Persist())
				}
			}
		})
	}
	wg.Wait()

	signatures, err := s.GetSignaturesForKeyBy(ctx, user, "signed", user)
	require.NoError(t, err)
	assert.Len(t, signatures, 8*200)
	dropped, err := s.DropSignaturesByKey(ctx, user, "key-0-0")
	require.NoError(t, err)
	assert.EqualValues(t, 1, dropped)
}
