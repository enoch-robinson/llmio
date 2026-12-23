package chatgpt

import "time"

// WithCatalog serializes short database provisioning with sign-out, account
// replacement and catalog changes. The callback must not call back into m.
func (m *Manager) WithCatalog(authorizedAt time.Time, upstream string, fn func(providerID uint) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.data.status()
	if authorizedAt.IsZero() || !s.AuthorizedAt.Equal(authorizedAt) || !s.AllowsModel(s.ProviderID, upstream) {
		return ErrUnavailable
	}
	return fn(s.ProviderID)
}
