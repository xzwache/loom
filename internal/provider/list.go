package provider

import (
	"fmt"
	"strings"
)

// List holds the providers in the order the menu shows them.
type List []Provider

func (l List) Names() []string {
	names := make([]string, 0, len(l))
	for _, p := range l {
		names = append(names, p.Name())
	}
	return names
}

func (l List) Find(name string) (Provider, error) {
	for _, p := range l {
		if p.Name() == name {
			return p, nil
		}
	}
	return nil, fmt.Errorf("unknown provider %q; loom has: %s", name, strings.Join(l.Names(), ", "))
}
