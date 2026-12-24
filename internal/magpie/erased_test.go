package magpie

import (
	"errors"
	"strings"
	"testing"

	"github.com/kyle-visner/jaybase"
)

// erasingBackend returns null for erased events, as the event store does.
type erasingBackend struct {
	storageBackend
	erased map[string]bool
	scrub  bool
}

func (b *erasingBackend) NodesFromRoot(root string) ([]jaybase.Node, error) {
	nodes, err := b.storageBackend.NodesFromRoot(root)
	for i := range nodes {
		if b.scrub && b.erased[nodes[i].Hash] {
			nodes[i].EntityID, nodes[i].Command = "", ""
		}
	}
	return nodes, err
}

func (b *erasingBackend) NodePayload(node jaybase.Node) ([]byte, error) {
	if b.erased[node.Hash] {
		return []byte("null"), nil
	}
	return b.storageBackend.NodePayload(node)
}

// eraseEvents erases every event that match selects and returns their count.
func eraseEvents(t *testing.T, s *Store, match func(Node) bool) int {
	t.Helper()
	backend, ok := s.db.(*erasingBackend)
	if !ok {
		backend = &erasingBackend{storageBackend: s.db, erased: map[string]bool{}}
		s.db = backend
	}
	root, err := s.currentRoot()
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := s.NodesFromRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, node := range nodes {
		if match(node) {
			backend.erased[node.Hash] = true
			count++
		}
	}
	if count == 0 {
		t.Fatal("no event matched the erasure")
	}
	return count
}

func eraseEntity(t *testing.T, s *Store, id string) {
	t.Helper()
	eraseEvents(t, s, func(node Node) bool { return node.EntityID == id })
}

func erasedTestInvoice(t *testing.T, s *Store, owner Context) (Customer, Invoice, Account) {
	t.Helper()
	cash := mustRoleAccount(t, s, owner, "1000", "Cash", AccountAsset, AccountRoleOperatingCash)
	revenue := mustRoleAccount(t, s, owner, "4000", "Revenue", AccountRevenue, AccountRoleDefaultServiceRevenue)
	customer, _, err := s.UpsertCustomer(owner, Customer{Name: "Erased Customer"})
	if err != nil {
		t.Fatal(err)
	}
	invoice, _, err := s.CreateInvoice(owner, Invoice{
		InvoiceNumber: "INV-1", CustomerID: customer.ID, InvoiceDate: "2026-06-10",
		LineItems:     []InvoiceLineItem{{Description: "Service", RevenueAccountID: revenue.ID, Quantity: 1, UnitAmountCents: 100, AmountCents: 100}},
		SubtotalCents: 100, TotalCents: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	return customer, invoice, cash
}

func TestErasedCustomerLeavesInvoicesUsable(t *testing.T) {
	for _, scrub := range []bool{false, true} {
		s, owner := newTestStore(t)
		customer, invoice, cash := erasedTestInvoice(t, s, owner)
		eraseEntity(t, s, customer.ID)
		s.db.(*erasingBackend).scrub = scrub

		st := mustState(t, s)
		if len(st.Customers) != 0 || st.Invoices[invoice.ID].InvoiceNumber != "INV-1" || st.erasedCount(TypeCustomer) != 1 {
			t.Fatalf("scrub=%v: unexpected state after erasure: %#v", scrub, st)
		}
		if _, _, err := s.MarkInvoicePaid(owner, invoice.ID, InvoicePaymentRequest{Date: "2026-06-11", AmountCents: 100, CashAccountID: cash.ID}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestErasedVersionNeverRevertsToAnOlderOne(t *testing.T) {
	s, owner := newTestStore(t)
	customer, first, err := s.UpsertCustomer(owner, Customer{Name: "Old Name"})
	if err != nil {
		t.Fatal(err)
	}
	customer.Name = "New Name"
	if _, _, err = s.UpsertCustomer(owner, customer); err != nil {
		t.Fatal(err)
	}
	eraseEvents(t, s, func(node Node) bool { return node.EntityID == customer.ID && node.Hash != first })
	if got := mustState(t, s).Customers; len(got) != 0 {
		t.Fatalf("an older version became current: %#v", got)
	}
	backend := s.db.(*erasingBackend)
	backend.erased = map[string]bool{first: true}
	if got := mustState(t, s).Customers[customer.ID].Name; got != "New Name" {
		t.Fatalf("a later version was lost: %q", got)
	}
}

func TestErasedAccount(t *testing.T) {
	s, owner := newTestStore(t)
	cash := mustAccount(t, s, owner, "Cash", AccountAsset)
	equity := mustAccount(t, s, owner, "Equity", AccountEquity)
	if _, _, err := s.SetAccountNumber(owner, cash.ID, "1000"); err != nil {
		t.Fatal(err)
	}
	eraseEvents(t, s, func(node Node) bool { return node.EntityID == cash.ID && node.Command == CmdLedgerAccountCreate })
	if got := mustState(t, s).Accounts[cash.ID].Number; got != "1000" {
		t.Fatalf("the surviving update did not restore the account: %q", got)
	}
	postManual(t, s, owner, "2026-06-10", "Opening", cash, equity, 100)
	eraseEntity(t, s, cash.ID)
	for name, report := range map[string]func() error{
		"trial balance":  func() error { _, err := s.TrialBalance(owner, "2026-06-30"); return err },
		"profit loss":    func() error { _, err := s.ProfitLoss(owner, "2026-06-01", "2026-06-30"); return err },
		"balance sheet":  func() error { _, err := s.BalanceSheet(owner, "2026-06-30"); return err },
		"general ledger": func() error { _, err := s.GeneralLedger(owner, "2026-06-01", "2026-06-30"); return err },
	} {
		if err := report(); err == nil || !strings.Contains(err.Error(), cash.ID) {
			t.Fatalf("%s with an erased account: %v", name, err)
		}
	}
	// Its last day before the posting is unaffected.
	if _, err := s.TrialBalance(owner, "2026-06-09"); err != nil {
		t.Fatal(err)
	}
	if again := mustAccount(t, s, owner, "Cash", AccountAsset); again.ID != cash.ID {
		t.Fatalf("recreated account has ID %s, want %s", again.ID, cash.ID)
	}
	if _, err := s.TrialBalance(owner, "2026-06-30"); err != nil {
		t.Fatal(err)
	}
}

func TestErasedJournalIsCountedAndDoesNotBlockClose(t *testing.T) {
	s, owner := newTestStore(t)
	bank := mustRoleAccount(t, s, owner, "1010", "Bank", AccountAsset, AccountRoleBankAccount)
	revenue := mustRoleAccount(t, s, owner, "4000", "Revenue", AccountRevenue, AccountRoleDefaultServiceRevenue)
	statement, _, err := s.ImportBankStatement(owner, bankStatementFixture(bank, "erased", 0, 100))
	if err != nil {
		t.Fatal(err)
	}
	transaction, _, err := s.ImportBankTransaction(owner, bankTransactionFixture(statement, "erased-income", "2026-06-15", 100))
	if err != nil {
		t.Fatal(err)
	}
	transaction, _, err = s.PostBankTransaction(owner, transaction.ID, revenue.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CompleteBankReconciliation(owner, statement.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompletePeriodClose(owner, "2026-06-30"); err != nil {
		t.Fatal(err)
	}
	eraseEntity(t, s, transaction.ActiveJournalEntryIDs[0])

	report, err := s.TrialBalance(owner, "2026-06-30")
	if err != nil {
		t.Fatal(err)
	}
	if report.Provenance.ErasedJournals != 1 || report.TotalDebitCents != 0 {
		t.Fatalf("report does not show the erasure: %#v", report)
	}
	if _, err := s.BuildClosePackage(owner, "2026-06-30"); err == nil || !strings.Contains(err.Error(), "permanently erased") {
		t.Fatalf("a sealed package with an erased journal: %v", err)
	}
	// A bank account must be reconciled through the date; nothing else blocks.
	preview, err := s.PreviewPeriodClose(owner, "2026-07-31")
	if err != nil {
		t.Fatal(err)
	}
	if hasBlocker(preview, "missing_linked_journal") {
		t.Fatalf("an erased journal blocks every later close: %#v", preview.Blockers)
	}
}

func TestErasedBankTransactionStaysErasedInItsTransfer(t *testing.T) {
	pair := func(t *testing.T) (*Store, Context, []string) {
		s, owner := newTestStore(t)
		ids := []string{}
		for i, name := range []string{"bank-a", "bank-b"} {
			amount := int64(100 - 200*i)
			account := mustRoleAccount(t, s, owner, "101"+int64String(int64(i)), name, AccountAsset, AccountRoleBankAccount)
			statement, _, err := s.ImportBankStatement(owner, bankStatementFixture(account, name, 0, amount))
			if err != nil {
				t.Fatal(err)
			}
			transaction, _, err := s.ImportBankTransaction(owner, bankTransactionFixture(statement, name, "2026-06-15", amount))
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, transaction.ID)
		}
		return s, owner, ids
	}

	s, owner, ids := pair(t)
	if _, _, err := s.PairBankTransfer(owner, ids[0], ids[1]); err != nil {
		t.Fatal(err)
	}
	eraseEntity(t, s, ids[0])
	st := mustState(t, s)
	if _, exists := st.BankTransactions[ids[0]]; exists || st.BankTransactions[ids[1]].Status != BankTransactionPaired {
		t.Fatalf("unexpected transactions: %#v", st.BankTransactions)
	}

	s, owner, ids = pair(t)
	if _, _, err := s.PairBankTransfer(owner, ids[0], ids[1]); err != nil {
		t.Fatal(err)
	}
	if eraseEvents(t, s, func(node Node) bool { return node.Command == CmdBankTransferPair }) != 1 {
		t.Fatal("expected one transfer event")
	}
	if st := mustState(t, s); len(st.BankTransactions) != 0 || st.erasedCount(TypeBankTransaction) != 1 {
		t.Fatalf("a paired transaction became postable again: %#v", st.BankTransactions)
	}

	// Transactions outlive an erased statement and can still be worked on.
	s, owner, ids = pair(t)
	eraseEvents(t, s, func(node Node) bool { return node.Type == TypeBankStatement })
	if _, _, err := s.PairBankTransfer(owner, ids[0], ids[1]); err != nil {
		t.Fatal(err)
	}
}

func TestErasedPeriodCloseCanBeClosedAgain(t *testing.T) {
	s, owner := newTestStore(t)
	cash := mustAccount(t, s, owner, "Cash", AccountAsset)
	equity := mustAccount(t, s, owner, "Equity", AccountEquity)
	first, err := s.CompletePeriodClose(owner, "2026-05-31")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReopenPeriod(owner, "2026-05-31", "correction"); err != nil {
		t.Fatal(err)
	}
	eraseEntity(t, s, first.ID)
	postManual(t, s, owner, "2026-05-15", "Correction", cash, equity, 100)
	second, err := s.CompletePeriodClose(owner, "2026-05-31")
	if err != nil {
		t.Fatal(err)
	}
	if second.Revision != 2 {
		t.Fatalf("revision = %d, want 2", second.Revision)
	}
	if ref, err := s.db.NamedRef(first.Manifest.SnapshotName); err != nil || ref != first.Root {
		t.Fatalf("the erased close's ref moved: %q %v", ref, err)
	}
	if _, err := s.BuildClosePackage(owner, "2026-05-31"); err != nil {
		t.Fatal(err)
	}
}

func TestErasedSettingsAndAccessRecords(t *testing.T) {
	s, owner := newTestStore(t)
	if _, _, err := s.SetAccountingBasis(owner, AccountingBasisAccrual); err != nil {
		t.Fatal(err)
	}
	cash := mustAccount(t, s, owner, "Cash", AccountAsset)
	equity := mustAccount(t, s, owner, "Equity", AccountEquity)
	postManual(t, s, owner, "2026-05-15", "Opening", cash, equity, 100)
	if _, err := s.UpsertUser(owner, User{ID: "ada", Role: "Admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertRole(owner, defaultRoles()["Owner"]); err != nil {
		t.Fatal(err)
	}
	eraseEvents(t, s, func(node Node) bool {
		return node.Type == TypeBookSettings || node.Type == TypeStoreInit || node.Type == TypeRBACRole || node.Type == TypeRBACUser
	})
	st := mustState(t, s)
	if st.Settings.AccountingBasis != AccountingBasisAccrual {
		t.Fatalf("basis = %s, want the one the journals use", st.Settings.AccountingBasis)
	}
	if _, exists := st.Users["ada"]; exists {
		t.Fatal("an erased user kept access")
	}
	if err := EnsurePermission(st, owner, PermissionRBACManage); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteInitialRoot(owner); err != nil {
		t.Fatal(err)
	}
	if got := mustState(t, s).Root; got != st.Root {
		t.Fatal("an initialized book was initialized again")
	}
}

func TestUnexplainedMissingRecordsStillFail(t *testing.T) {
	s, owner := newTestStore(t)
	customer, _, err := s.UpsertCustomer(owner, Customer{Name: "Erased"})
	if err != nil {
		t.Fatal(err)
	}
	eraseEntity(t, s, customer.ID)
	if _, err := s.appendEvent(owner, TypeInvoice, "inv:missing", CmdInvoicePost, wrapEvent("invoice.update", invoiceUpdatePayload{Invoice: Invoice{ID: "inv:missing"}}), false); err != nil {
		t.Fatal(err)
	}
	var app *AppError
	if _, err := s.LoadState(); !errors.As(err, &app) || !strings.Contains(app.Message, "unknown invoice") {
		t.Fatalf("an update to a record that never existed was accepted: %v", err)
	}
}
