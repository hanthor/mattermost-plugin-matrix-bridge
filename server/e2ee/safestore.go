package e2ee

import (
	"context"
	"maps"
	"sync"

	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/id"
)

// SafeStore is a crypto.MemoryStore that several goroutines may use at once.
//
// The library's store (checked up to v0.34.0) changes its signature and
// cross-signing maps while holding only the read lock, and hands out maps that
// it goes on changing. Two device lists fetched at the same moment then end
// the whole process with "concurrent map writes". The methods below run one at
// a time and return copies.
type SafeStore struct {
	*crypto.MemoryStore
	// mu is always taken before the library's own lock.
	mu sync.Mutex
}

// NewSafeStore makes an empty store that calls onSave after changes.
func NewSafeStore(onSave func() error) *SafeStore {
	return &SafeStore{MemoryStore: crypto.NewMemoryStore(onSave)}
}

func (s *SafeStore) PutSignature(ctx context.Context, signedUser id.UserID, signedKey id.Ed25519, signer id.UserID, signerKey id.Ed25519, signature string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.MemoryStore.PutSignature(ctx, signedUser, signedKey, signer, signerKey, signature)
}

func (s *SafeStore) GetSignaturesForKeyBy(ctx context.Context, user id.UserID, key id.Ed25519, signer id.UserID) (map[id.Ed25519]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	signatures, err := s.MemoryStore.GetSignaturesForKeyBy(ctx, user, key, signer)
	return maps.Clone(signatures), err
}

func (s *SafeStore) IsKeySignedBy(ctx context.Context, user id.UserID, key id.Ed25519, signer id.UserID, signerKey id.Ed25519) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.MemoryStore.IsKeySignedBy(ctx, user, key, signer, signerKey)
}

func (s *SafeStore) DropSignaturesByKey(ctx context.Context, user id.UserID, key id.Ed25519) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.MemoryStore.DropSignaturesByKey(ctx, user, key)
}

func (s *SafeStore) PutCrossSigningKey(ctx context.Context, user id.UserID, usage id.CrossSigningUsage, key id.Ed25519) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.MemoryStore.PutCrossSigningKey(ctx, user, usage, key)
}

func (s *SafeStore) GetCrossSigningKeys(ctx context.Context, user id.UserID) (map[id.CrossSigningUsage]id.CrossSigningKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys, err := s.MemoryStore.GetCrossSigningKeys(ctx, user)
	return maps.Clone(keys), err
}

func (s *SafeStore) ResetMasterKeyTOFU(ctx context.Context, user id.UserID, key id.Ed25519) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.MemoryStore.ResetMasterKeyTOFU(ctx, user, key)
}

func (s *SafeStore) PutDevice(ctx context.Context, user id.UserID, device *id.Device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.MemoryStore.PutDevice(ctx, user, device)
}

func (s *SafeStore) PutDevices(ctx context.Context, user id.UserID, devices map[id.DeviceID]*id.Device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.MemoryStore.PutDevices(ctx, user, maps.Clone(devices)) // the caller keeps using its map
}

func (s *SafeStore) GetDevices(ctx context.Context, user id.UserID) (map[id.DeviceID]*id.Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	devices, err := s.MemoryStore.GetDevices(ctx, user)
	return maps.Clone(devices), err
}
