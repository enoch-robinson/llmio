package chatgpt

import "time"

func (m *Manager) WithAuthorizedProvider(authorizedAt time.Time, fn func(providerID uint) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.data.View
	if authorizedAt.IsZero() || !s.AuthorizedAt.Equal(authorizedAt) || !s.granted() || s.ProviderID == 0 {
		return ErrUnavailable
	}
	return fn(s.ProviderID)
}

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
