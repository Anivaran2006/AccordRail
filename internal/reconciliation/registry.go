package reconciliation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
)

// RuleSet is one released version of the reconciliation rules. Once a version
// has been used for a run its behaviour must never change: Reconcile must give
// the same result for the same input for as long as the version is registered.
type RuleSet interface {
	// Version is the identifier recorded with every run, such as "v1".
	Version() string
	// Reconcile validates and evaluates an input that names this version.
	Reconcile(in ReconciliationInput) (ReconciliationRun, error)
}

// A version is "v" and a number, so that moving names such as "latest" or
// "v1-draft" cannot be registered.
var versionPattern = regexp.MustCompile(`^v[1-9][0-9]*$`)

// Registry holds rule sets by version. It cannot be changed after NewRegistry,
// so it is safe for concurrent use.
type Registry struct {
	ruleSets map[string]RuleSet
}

// NewRegistry builds a registry. It rejects a version that is not of the form
// "v<number>" and a version given twice.
func NewRegistry(ruleSets ...RuleSet) (*Registry, error) {
	registry := &Registry{ruleSets: make(map[string]RuleSet, len(ruleSets))}
	for _, ruleSet := range ruleSets {
		version := ruleSet.Version()
		if !versionPattern.MatchString(version) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidRuleSetVersion, version)
		}
		if _, ok := registry.ruleSets[version]; ok {
			return nil, fmt.Errorf("%w: %q", ErrDuplicateRuleSet, version)
		}
		registry.ruleSets[version] = ruleSet
	}
	return registry, nil
}

// released holds every rule set this build can run and replay. Add new versions
// here and never remove one that has been used.
var released = func() *Registry {
	registry, err := NewRegistry(ruleSetV1{})
	if err != nil {
		panic(err)
	}
	return registry
}()

// Reconcile applies exactly the rule set named by in.RuleSetVersion. An
// unregistered version returns an *UnknownRuleSetError; no other version is
// used in its place.
func (r *Registry) Reconcile(in ReconciliationInput) (ReconciliationRun, error) {
	ruleSet, ok := r.ruleSets[in.RuleSetVersion]
	if !ok {
		return ReconciliationRun{}, &UnknownRuleSetError{Version: in.RuleSetVersion}
	}
	return ruleSet.Reconcile(in)
}

// Replay reruns a recorded input under the rule set version it names.
//
// The request is the JSON encoding of a ReconciliationInput, as found in the
// "input" field of an encoded run. A field this build does not know is an error,
// so that part of a record is never silently ignored. Encoding the returned run
// with encoding/json gives the same bytes for the same input and version.
func (r *Registry) Replay(request []byte) (ReconciliationRun, error) {
	decoder := json.NewDecoder(bytes.NewReader(request))
	decoder.DisallowUnknownFields()
	var in ReconciliationInput
	if err := decoder.Decode(&in); err != nil {
		return ReconciliationRun{}, fmt.Errorf("%w: decode replay request: %w", ErrInvalidInput, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ReconciliationRun{}, fmt.Errorf("%w: data after replay request", ErrInvalidInput)
	}
	return r.Reconcile(in)
}

// Reconcile runs Registry.Reconcile on the released rule sets.
func Reconcile(in ReconciliationInput) (ReconciliationRun, error) {
	return released.Reconcile(in)
}

// Replay runs Registry.Replay on the released rule sets.
func Replay(request []byte) (ReconciliationRun, error) {
	return released.Replay(request)
}
