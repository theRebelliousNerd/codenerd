package core

// SetVirtualStore attaches a VirtualStore so virtual predicates can be resolved
// via the native external predicate API.
//
// At evaluation time, the kernel binds the callbacks for external predicates
// that are declared in the current program.
func (k *RealKernel) SetVirtualStore(vs *VirtualStore) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.virtualStore = vs
	// Mark policy dirty so external predicates get re-registered on next eval
	k.markPolicyDirtyLocked()
}

// GetVirtualStore returns the currently attached VirtualStore (if any).
func (k *RealKernel) GetVirtualStore() *VirtualStore {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.virtualStore
}
