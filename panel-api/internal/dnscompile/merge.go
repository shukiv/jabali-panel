package dnscompile

import "strings"

// MergeChild adds a subdomain's compiled records to its parent's compiled zone
// (GH #2846). Both slices hold FQDN names, as Compile writes them.
//
// The child's SOA and every NS record at the child apex are dropped: the
// parent's SOA and delegation own that part of the name space. Everything else
// is kept as is, except a record named outside the child's apex and its
// subtree, which is dropped: a record the child's own zone could not serve must
// not end up in the parent's zone.
//
// When the parent's records already hold the child apex or any name below it
// (the parent's own rows, or a child merged before this one), the child is not
// merged: the first return value is nil and the second is the conflicting
// name. The caller treats that as "keep the child in its own zone".
func MergeChild(parent []Record, childApex string, child []Record) ([]Record, string) {
	apex := strings.ToLower(strings.TrimSuffix(childApex, "."))
	for _, r := range parent {
		n := strings.ToLower(strings.TrimSuffix(r.Name, "."))
		if n == apex || strings.HasSuffix(n, "."+apex) {
			return nil, r.Name
		}
	}
	out := make([]Record, len(parent), len(parent)+len(child))
	copy(out, parent)
	for _, r := range child {
		n := strings.ToLower(strings.TrimSuffix(r.Name, "."))
		if n != apex && !strings.HasSuffix(n, "."+apex) {
			continue
		}
		if strings.EqualFold(r.Type, "SOA") {
			continue
		}
		if strings.EqualFold(r.Type, "NS") && strings.EqualFold(strings.TrimSuffix(r.Name, "."), apex) {
			continue
		}
		out = append(out, r)
	}
	return out, ""
}
