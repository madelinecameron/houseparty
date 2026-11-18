package registry

import (
	"net"
	"net/url"
	"strings"
)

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
	byAddr     map[string]Ref
}

// Own indexes what the given envs claim. A service contributes its provider
// resource (when it declares a provider_id), its host (when it declares one)
// and the host its health check calls; any may be absent. A host given as an
// IP address is matched against node addresses, not names: its first label
// is just the first octet.
func Own(envs []*Env) *Ownership {
	o := &Ownership{
		byResource: map[string]Ref{},
		byHost:     map[string]Ref{},
		byAddr:     map[string]Ref{},
	}
	for _, env := range envs {
		for _, svc := range env.Services {
			ref := Ref{Project: env.Project, Env: env.Env, Service: svc.Name}
			if svc.ProviderID != "" {
				o.byResource[resourceKey(svc.Provider, svc.ProviderID)] = ref
			}
			if svc.Host != "" {
				o.claimHost(svc.Host, ref)
			}
		}
	}
	// A declared machine is claimed by its env even when no service runs on
	// it, so an LXC or a dev VM is not reported as untracked.
	for _, env := range envs {
		ref := Ref{Project: env.Project, Env: env.Env}
		for _, m := range env.Machines {
			if key := resourceKey(m.Provider, m.ProviderID); m.ProviderID != "" {
				if _, taken := o.byResource[key]; !taken {
					o.byResource[key] = ref
				}
			}
			o.claimHost(m.Name, ref)
		}
	}
	for _, env := range envs {
		for _, svc := range env.Services {
			if h := healthHost(svc.Health); h != "" {
				o.claimHost(h, Ref{Project: env.Project, Env: env.Env, Service: svc.Name})
			}
		}
	}
	return o
}

// claimHost records a host for ref unless it is already claimed. Declared
// hosts are claimed before health-check hosts, so the service that runs on a
// node wins over one that only probes it.
func (o *Ownership) claimHost(host string, ref Ref) {
	index, key := o.byHost, ShortHost(host)
	if ip := net.ParseIP(host); ip != nil {
		index, key = o.byAddr, ip.String()
	}
	if _, taken := index[key]; !taken {
		index[key] = ref
	}
}

// healthHost is the host an HTTP health check calls, or "" when there is none.
func healthHost(h *Health) string {
	if h == nil || h.HTTP == "" {
		return ""
	}
	u, err := url.Parse(h.HTTP)
	if err != nil {
		return ""
	}
	return u.Hostname()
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

// Node returns the service that claims a tailnet node, by its short name or
// by any of its addresses.
func (o *Ownership) Node(host string, addrs []string) (Ref, bool) {
	if ref, ok := o.Host(host); ok {
		return ref, true
	}
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip == nil {
			continue
		}
		if ref, ok := o.byAddr[ip.String()]; ok {
			return ref, true
		}
	}
	return Ref{}, false
}

func resourceKey(provider, id string) string { return provider + "/" + id }

// ShortHost reduces a host to its first label, dropping any trailing dot, so
// "web.tail1234.ts.net." and "web" compare equal.
func ShortHost(h string) string {
	return strings.SplitN(strings.TrimSuffix(h, "."), ".", 2)[0]
}
