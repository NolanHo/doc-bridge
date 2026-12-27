package backend

import (
	"fmt"
	"sort"
	"strings"
)

// Factory creates a Backend instance.
type Factory func() Backend

// Registry maps backend names (and aliases) to constructors.
type Registry struct {
	factories map[string]Factory
	canonical []string
}

func NewRegistry() *Registry {
	return &Registry{factories: map[string]Factory{}}
}

func (r *Registry) Register(name string, factory Factory, aliases ...string) {
	key := strings.ToLower(strings.TrimSpace(name))
	r.factories[key] = factory
	r.canonical = append(r.canonical, key)
	for _, a := range aliases {
		r.factories[strings.ToLower(strings.TrimSpace(a))] = factory
	}
}

func (r *Registry) Get(name string) (Backend, error) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		key = "siyuan"
	}
	f, ok := r.factories[key]
	if !ok {
		return nil, fmt.Errorf("unsupported backend %q (supported: %s)", name, strings.Join(r.Names(), ", "))
	}
	return f(), nil
}

func (r *Registry) Names() []string {
	cp := append([]string(nil), r.canonical...)
	sort.Strings(cp)
	return cp
}
