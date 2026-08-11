package registry

import "strings"

// Ownership answers one question about a scope of manifests: does anything in
// the registry claim this live thing?
//
// Both the reconciler and the cost estimator need that answer over the same
// provider inventory — one to report an untracked resource as drift, the other
// to price it as an orphan. They previously each built their own index off the
// same `provider/provider_id` key, which meant two definitions of "untracked"
// that could disagree. There is one here instead.
type Ownership struct {
	byResource map[string]Ref
	byHost     map[string]Ref
}

// Own indexes what the given envs claim. A service contributes its provider
// resource (when it declares a provider_id) and its host (when it declares
// one); either may be absent.
func Own(envs []*Env) *Ownership {
	o := &Ownership{
		byResource: map[string]Ref{},
		byHost:     map[string]Ref{},
	}
	for _, env := range envs {
		for _, svc := range env.Services {
			ref := Ref{Project: env.Project, Env: env.Env, Service: svc.Name}
			if svc.ProviderID != "" {
				o.byResource[resourceKey(svc.Provider, svc.ProviderID)] = ref
			}
			if svc.Host != "" {
				o.byHost[ShortHost(svc.Host)] = ref
			}
		}
	}
	return o
}

// Resource returns the service that claims a provider resource, if any.
func (o *Ownership) Resource(provider, id string) (Ref, bool) {
	ref, ok := o.byResource[resourceKey(provider, id)]
	return ref, ok
}

// Host returns the service that claims a tailnet host, if any. Hosts are
// matched on their short name, so a MagicDNS name and its FQDN agree.
func (o *Ownership) Host(host string) (Ref, bool) {
	ref, ok := o.byHost[ShortHost(host)]
	return ref, ok
}

func resourceKey(provider, id string) string { return provider + "/" + id }

// ShortHost reduces a host to its first label, dropping any trailing dot, so
// "web.tail1234.ts.net." and "web" compare equal.
func ShortHost(h string) string {
	return strings.SplitN(strings.TrimSuffix(h, "."), ".", 2)[0]
}
