package auth

// PublishModelSourceIfCurrent serializes source worker changes against credential
// mutation. publish must be fast and must not re-enter this manager. Callers may
// acquire source/config locks inside publish, never before this method.
func (m *Manager) PublishModelSourceIfCurrent(base *Auth, publish func() bool) bool {
	if m == nil || base == nil || base.ID == "" || publish == nil {
		return false
	}
	release := m.lockAuthMutation(base.ID)
	defer release()
	m.mu.RLock()
	current := m.auths[base.ID]
	matches := current != nil && current.ProxyURL == base.ProxyURL &&
		modelRegistrationInputsMatch(current, base.RegistrationEpoch, base.Prefix, base.Provider,
			base.Disabled || base.Status == StatusDisabled, base.AuthKind(), base.Attributes)
	m.mu.RUnlock()
	return matches && publish()
}

// PublishModelSourceIfAbsent fences removal cleanup against a concurrent re-add.
// publish must not re-enter the manager.
func (m *Manager) PublishModelSourceIfAbsent(id string, publish func() bool) bool {
	if m == nil || id == "" || publish == nil {
		return false
	}
	release := m.lockAuthMutation(id)
	defer release()
	m.mu.RLock()
	absent := m.auths[id] == nil
	m.mu.RUnlock()
	return absent && publish()
}
