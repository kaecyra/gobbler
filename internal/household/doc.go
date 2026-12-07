// Package household is the tenancy store (ADR-00018): households, their
// members and the invitations that create both. An email belongs to at most
// one household. Nobody joins a household without an invitation addressed to
// their email, and nobody starts one without an operator's invitation, except
// from a shared recipe page while the operator's sign-up setting is on
// (ADR-00060). The SQL is in queries/, generated into householddb
// (ADR-00014). It also carries the request's household on the context, which
// the web layer sets once the request's identity is verified and handlers
// read.
//
// The operator's household list and its actions (ADR-00062) are here too:
// ListForOperator, Rename, Suspend, Unsuspend, SetOperatorNote, IsSuspended
// and RecordSeen. Only ListForOperator reads the operator's note; Household,
// the type members are shown, has no field for it.
package household
