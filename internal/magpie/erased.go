package magpie

import (
	"bytes"
	"sort"
	"strings"
)

// ErasedRecords describes the Magpie events whose contents were permanently
// erased in the event store. It is absent from a book with no erasures.
type ErasedRecords struct {
	// Events counts erased events by catalog type.
	Events map[string]int `json:"events"`
	// EntityIDs lists the erased events' entities by catalog type. An event
	// whose entity ID was scrubbed too is only counted.
	EntityIDs map[string][]string `json:"entity_ids"`
	// unidentified marks types with an erased event that names no entity.
	unidentified map[string]bool
}

// isErasedPayload reports whether the event store returned null in place of an
// erased payload. Magpie always writes an envelope object, never null.
func isErasedPayload(payload []byte) bool {
	return bytes.Equal(bytes.TrimSpace(payload), []byte("null"))
}

func canonicalType(typ string) string {
	if current, ok := legacyTypeAliases[typ]; ok {
		return current
	}
	return typ
}

// wasErased reports whether a missing record is explained by an erasure. An
// erased event that names no entity can explain any missing record of its type.
func (st State) wasErased(typ, id string) bool {
	if st.Erased == nil {
		return false
	}
	return st.Erased.unidentified[typ] || st.Erased.names(typ, id)
}

func (e *ErasedRecords) names(typ, id string) bool {
	if e == nil {
		return false
	}
	for _, erased := range e.EntityIDs[typ] {
		if erased == id {
			return true
		}
	}
	return false
}

func (st State) erasedCount(typ string) int {
	if st.Erased == nil {
		return 0
	}
	return st.Erased.Events[typ]
}

func (st *State) recordErased(typ, id string) {
	if st.Erased == nil {
		st.Erased = &ErasedRecords{
			Events: map[string]int{}, EntityIDs: map[string][]string{}, unidentified: map[string]bool{},
		}
	}
	st.Erased.Events[typ]++
	if id == "" {
		st.Erased.unidentified[typ] = true
		return
	}
	if st.Erased.names(typ, id) {
		return
	}
	st.Erased.EntityIDs[typ] = append(st.Erased.EntityIDs[typ], id)
}

// applyErased replays an event whose contents are gone. The record leaves the
// book, so that an older value never becomes current again. A later event holds
// the whole record and brings it back.
func applyErased(st *State, node Node) {
	typ, id := canonicalType(node.Type), node.EntityID
	switch typ {
	case TypeStoreInit:
		// Every book starts from the same defaults, so they can be restored.
		st.recordErased(typ, id)
		st.Roles = defaultRoles()
		st.Users = map[string]User{"owner": {ID: "owner", Role: "Owner"}}
		return
	case TypeBankTransaction:
		if _, exists := st.BankTransactions[id]; !exists {
			if from, to, ok := transferPairIDs(*st, id); ok {
				st.recordErased(typ, from)
				st.recordErased(typ, to)
				st.Erased.Events[typ]-- // One event names both transactions.
				delete(st.BankTransactions, from)
				delete(st.BankTransactions, to)
				return
			}
		}
		delete(st.BankTransactions, id)
	case TypeRBACRole:
		name := strings.TrimPrefix(id, "role:")
		delete(st.Roles, name)
		if name == "Owner" {
			// Without this role nobody could administer the book again.
			st.Roles[name] = defaultRoles()[name]
		}
	case TypeRBACUser:
		delete(st.Users, strings.TrimPrefix(id, "user:"))
	case TypeBookSettings:
		st.Settings = DefaultBookSettings()
	case TypeLedgerAccount:
		delete(st.Accounts, id)
	case TypeLedgerJournal:
		delete(st.JournalEntries, id)
		for key, journalID := range st.SourceKeys {
			if journalID == id {
				delete(st.SourceKeys, key)
			}
		}
	case TypeCustomer:
		delete(st.Customers, id)
	case TypeInvoice:
		delete(st.Invoices, id)
	case TypePayout:
		delete(st.Payouts, id)
	case TypeBankStatement:
		delete(st.BankStatements, id)
	case TypeNote:
		delete(st.Notes, id)
	case TypePeriodClose:
		delete(st.PeriodCloses, id)
	}
	st.recordErased(typ, id)
}

// transferPairIDs splits a transfer event's entity ID, "first:second", into the
// transactions it names. Transaction IDs may contain colons themselves.
func transferPairIDs(st State, id string) (string, string, bool) {
	known := func(transactionID string) bool {
		_, ok := st.BankTransactions[transactionID]
		return ok || st.Erased.names(TypeBankTransaction, transactionID)
	}
	for i := range id {
		if id[i] == ':' && known(id[:i]) && known(id[i+1:]) {
			return id[:i], id[i+1:], true
		}
	}
	return "", "", false
}

// restoreErasedBasis recovers the accounting basis after its settings event was
// erased. The basis cannot change once a journal exists, so any journal has it.
func restoreErasedBasis(st *State) {
	if st.erasedCount(TypeBookSettings) == 0 || st.Settings.UpdatedBy != "" {
		return
	}
	if entries := sortedJournals(*st); len(entries) > 0 {
		st.Settings.AccountingBasis = entries[len(entries)-1].AccountingBasis
	}
}

// checkErasedAccounts refuses a report whose journals post to an erased
// account. Leaving the amounts out would make the totals wrong.
func checkErasedAccounts(st State, through string) error {
	if st.erasedCount(TypeLedgerAccount) == 0 {
		return nil
	}
	missing := map[string]bool{}
	for _, entry := range st.JournalEntries {
		if entry.Date > through {
			continue
		}
		for _, posting := range entry.Postings {
			if _, ok := st.Accounts[posting.AccountID]; !ok {
				missing[posting.AccountID] = true
			}
		}
	}
	if len(missing) == 0 {
		return nil
	}
	ids := make([]string, 0, len(missing))
	for id := range missing {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return appErr(ErrValidation, "journals post to permanently erased account(s) %s; reopen each account's entity in the event store, then create the account again with its original name and type", strings.Join(ids, ", "))
}
