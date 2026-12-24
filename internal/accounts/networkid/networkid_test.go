package networkid

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeAccounts struct {
	mu       sync.Mutex
	accounts map[string]Account
	byName   map[string]string
	nextID   int
	created  int
}

func newFakeAccounts() *fakeAccounts {
	return &fakeAccounts{
		accounts: make(map[string]Account),
		byName:   make(map[string]string),
	}
}

func (f *fakeAccounts) add(a Account) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accounts[a.ID] = a
	f.byName[nameKey(a.Name)] = a.ID
}

func (f *fakeAccounts) remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.accounts[id]; ok {
		delete(f.byName, nameKey(a.Name))
		delete(f.accounts, id)
	}
}

func (f *fakeAccounts) GetAccount(_ context.Context, id string) (Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.accounts[id]
	if !ok {
		return Account{}, errors.New("not found")
	}
	return a, nil
}

func (f *fakeAccounts) NameExists(_ context.Context, key string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.byName[key]
	return ok, nil
}

func (f *fakeAccounts) CreateNetworkMember(_ context.Context, name string) (Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := nameKey(name)
	if _, exists := f.byName[key]; exists {
		return Account{}, ErrNameTaken
	}
	f.nextID++
	f.created++
	acct := Account{
		ID:             fmt.Sprintf("net-user-%d", f.nextID),
		Name:           name,
		Role:           "member",
		HasPassword:    false,
		HasPasskey:     false,
		AllowLocalAuth: false,
	}
	f.accounts[acct.ID] = acct
	f.byName[key] = acct.ID
	return acct, nil
}

func (f *fakeAccounts) SetAllowLocalAuth(_ context.Context, accountID string, allowed bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.accounts[accountID]
	if !ok {
		return errors.New("not found")
	}
	a.AllowLocalAuth = allowed
	f.accounts[accountID] = a
	return nil
}

type fakeVerifier struct {
	mu    sync.Mutex
	peers map[string]PeerIdentity
	err   error
	delay time.Duration
	calls atomic.Int32
}

func (v *fakeVerifier) IdentifyPeer(ctx context.Context, providerID, peerRef string) (PeerIdentity, error) {
	v.calls.Add(1)
	v.mu.Lock()
	delay := v.delay
	v.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return PeerIdentity{}, ctx.Err()
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.err != nil {
		return PeerIdentity{}, v.err
	}
	p, ok := v.peers[providerID+":"+peerRef]
	if !ok {
		return PeerIdentity{}, errors.New("unknown peer")
	}
	return p, nil
}

func TestIdentityKindMatchesProtoContract(t *testing.T) {
	if KindUnspecified != 0 || KindNone != 1 || KindUser != 2 || KindDevice != 3 || KindNameOnly != 4 {
		t.Fatalf("IdentityKind enum values diverged from remote_access.v1alpha1 proto contract")
	}
}

func TestProviderOptInAdminCheckRedactionAndDisableRevokesSessions(t *testing.T) {
	ctx := context.Background()
	accts := newFakeAccounts()
	accts.add(Account{ID: "admin-1", Name: "Vlad", Role: "admin", HasPassword: true})
	accts.add(Account{ID: "member-1", Name: "Maria", Role: "member"})

	verifier := &fakeVerifier{
		peers: map[string]PeerIdentity{
			"tailscale:ref-maria": {
				ProviderID:  "tailscale",
				Kind:        KindUser,
				PermanentID: "ts-user-42",
				Realm:       "tailscale",
				DisplayName: "Maria",
				Address:     "maria@example.com",
			},
		},
	}

	var (
		revokedMu sync.Mutex
		revoked   []string
	)
	mgr, err := NewManager(accts, verifier, WithSessionsRevoked(func(ids []string) {
		revokedMu.Lock()
		revoked = append(revoked, ids...)
		revokedMu.Unlock()
	}))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	secret := "0123456789abcdef0123456789abcdef"
	if err := mgr.RegisterProvider("tailscale", secret); err != nil {
		t.Fatalf("RegisterProvider: %v", err)
	}
	// Duplicate secret on a second provider MUST be rejected.
	if err := mgr.RegisterProvider("netbird", secret); !errors.Is(err, ErrInvalidProvider) {
		t.Fatalf("duplicate secret across providers err = %v, want ErrInvalidProvider", err)
	}

	// Secret must be redacted from String/GoString/LogValue/json.Marshal/slog.JSONHandler.
	cfg := ProviderConfig{ProviderID: "tailscale", Enabled: true, NewUserPolicy: PolicyRefuse, SharedSecret: secret}
	if strings.Contains(cfg.String(), secret) || strings.Contains(cfg.GoString(), secret) {
		t.Fatalf("ProviderConfig leaked secret in formatting")
	}
	if j, _ := json.Marshal(cfg); strings.Contains(string(j), secret) {
		t.Fatalf("ProviderConfig leaked secret in json.Marshal: %s", string(j))
	}

	// Non-admin CANNOT change provider policy.
	if err := mgr.SetProviderPolicy(ctx, "member-1", "tailscale", true, PolicyAllow); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member SetProviderPolicy err = %v, want ErrForbidden", err)
	}

	// Admin links Maria to passwordless member account.
	_, err = mgr.LinkIdentity(ctx, LinkInput{
		ActorAccountID:  "admin-1",
		TargetAccountID: "member-1",
		Peer:            verifier.peers["tailscale:ref-maria"],
	})
	if err != nil {
		t.Fatalf("LinkIdentity: %v", err)
	}

	// While provider is disabled, sign-in MUST fail.
	if _, err := mgr.SignIn(ctx, verifier.peers["tailscale:ref-maria"], "ref-maria"); !errors.Is(err, ErrProviderDisabled) {
		t.Fatalf("SignIn while disabled err = %v, want ErrProviderDisabled", err)
	}

	// Admin enables provider.
	if err := mgr.SetProviderPolicy(ctx, "admin-1", "tailscale", true, PolicyRefuse); err != nil {
		t.Fatalf("SetProviderPolicy: %v", err)
	}
	out, err := mgr.SignIn(ctx, verifier.peers["tailscale:ref-maria"], "ref-maria")
	if err != nil {
		t.Fatalf("SignIn: %v", err)
	}
	if out.SessionToken.Session.IsStepUpEligible() {
		t.Fatalf("network session must never be step-up eligible")
	}

	// Verify SignInOutcome & SessionToken redact raw token in JSONHandler and json.Marshal!
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	logger.Info("signed_in", "outcome", out, "token", out.SessionToken)
	if strings.Contains(logBuf.String(), out.SessionToken.Token) {
		t.Fatalf("slog.JSONHandler leaked raw session token: %s", logBuf.String())
	}
	if j, _ := json.Marshal(out); strings.Contains(string(j), out.SessionToken.Token) {
		t.Fatalf("json.Marshal(SignInOutcome) leaked raw session token")
	}

	// Disabling provider must revoke sessions immediately and trigger callback.
	if err := mgr.SetProviderPolicy(ctx, "admin-1", "tailscale", false, PolicyRefuse); err != nil {
		t.Fatalf("disable provider: %v", err)
	}
	revokedMu.Lock()
	gotRevoked := append([]string(nil), revoked...)
	revokedMu.Unlock()
	if len(gotRevoked) != 1 || gotRevoked[0] != out.SessionToken.Session.ID {
		t.Fatalf("revoked = %v, want [%s]", gotRevoked, out.SessionToken.Session.ID)
	}
	if _, err := mgr.ValidateSession(ctx, out.SessionToken.Token, verifier.peers["tailscale:ref-maria"], "ref-maria"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("ValidateSession after disable err = %v, want ErrSessionInvalid", err)
	}
}

func TestMiddlewareStripsHeadersAndBlocksSpoofingKindNoneAndNameOnly(t *testing.T) {
	ctx := context.Background()
	accts := newFakeAccounts()
	accts.add(Account{ID: "admin-1", Name: "Vlad", Role: "admin", HasPassword: true})

	verifier := &fakeVerifier{
		peers: map[string]PeerIdentity{
			"tailscale:direct": {
				ProviderID:  "tailscale",
				Kind:        KindUser,
				PermanentID: "ts-u1",
				Realm:       "tailscale",
				DisplayName: "Maria",
			},
			"tailscale:emptyrealm": {
				ProviderID:  "tailscale",
				Kind:        KindUser,
				PermanentID: "ts-u1",
				Realm:       "",
				DisplayName: "Maria",
			},
			"tailscale:subnet": {
				ProviderID:      "tailscale",
				Kind:            KindUser,
				PermanentID:     "ts-u2",
				Realm:           "tailscale",
				DisplayName:     "RouterUser",
				ViaSubnetRouter: true,
			},
			"tailscale:none": {
				ProviderID: "tailscale",
				Kind:       KindNone,
			},
			"tailscale:nameonly": {
				ProviderID:  "tailscale",
				Kind:        KindNameOnly,
				PermanentID: "ts-u1", // even if filled, KindNameOnly MUST NOT enter context!
				Realm:       "tailscale",
				DisplayName: "Maria",
			},
			"tailscale:wrongprov": {
				ProviderID:  "other-provider",
				Kind:        KindUser,
				PermanentID: "ts-u1",
				Realm:       "tailscale",
			},
		},
	}
	mgr, err := NewManager(accts, verifier)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	secret := "fedcba9876543210fedcba9876543210"
	if err := mgr.RegisterProvider("tailscale", secret); err != nil {
		t.Fatalf("RegisterProvider: %v", err)
	}
	if err := mgr.SetProviderPolicy(ctx, "admin-1", "tailscale", true, PolicyRefuse); err != nil {
		t.Fatalf("SetProviderPolicy: %v", err)
	}

	cases := []struct {
		name        string
		trusted     bool
		tokens      []string
		peers       []string
		extraHeader map[string]string
		wantPeer    bool
	}{
		{"untrusted strips forged headers", false, []string{secret}, []string{"direct"}, nil, false},
		{"wrong secret strips headers", true, []string{"wrong-secret-0000000000000000"}, []string{"direct"}, nil, false},
		{"duplicate token headers smuggled", true, []string{secret, secret}, []string{"direct"}, nil, false},
		{"X-Forwarded-For disqualifies", true, []string{secret}, []string{"direct"}, map[string]string{"X-Forwarded-For": "10.0.0.5"}, false},
		{"Forwarded disqualifies", true, []string{secret}, []string{"direct"}, map[string]string{"Forwarded": "for=192.0.2.1"}, false},
		{"subnet router gets no identity", true, []string{secret}, []string{"subnet"}, nil, false},
		{"KindNone gets no identity", true, []string{secret}, []string{"none"}, nil, false},
		{"empty realm gets no identity", true, []string{secret}, []string{"emptyrealm"}, nil, false},
		{"KindNameOnly never attaches auth peer", true, []string{secret}, []string{"nameonly"}, nil, false},
		{"conflicting providerID rejected", true, []string{secret}, []string{"wrongprov"}, nil, false},
		{"trusted direct user attaches peer and strips headers", true, []string{secret}, []string{"direct"}, nil, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				gotPeer          bool
				sawTokenHeader   bool
				sawPeerRefHeader bool
			)
			h := mgr.Middleware(func(*http.Request) bool { return tc.trusted })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sawTokenHeader = len(r.Header.Values(HeaderProviderToken)) > 0
				sawPeerRefHeader = len(r.Header.Values(HeaderProviderPeer)) > 0
				_, gotPeer = PeerFromContext(r.Context())
				w.WriteHeader(http.StatusOK)
			}))

			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/me", nil)
			for _, tok := range tc.tokens {
				req.Header.Add(HeaderProviderToken, tok)
			}
			for _, pr := range tc.peers {
				req.Header.Add(HeaderProviderPeer, pr)
			}
			for k, v := range tc.extraHeader {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if sawTokenHeader || sawPeerRefHeader {
				t.Fatalf("downstream handler saw provider headers! token=%v peer=%v", sawTokenHeader, sawPeerRefHeader)
			}
			if gotPeer != tc.wantPeer {
				t.Fatalf("gotPeer = %v, want %v", gotPeer, tc.wantPeer)
			}
		})
	}
}

func TestLinkingRulesPasskeyProtectionAndLastAuthMethod(t *testing.T) {
	ctx := context.Background()
	accts := newFakeAccounts()
	accts.add(Account{ID: "admin-1", Name: "Vlad", Role: "admin", HasPassword: true})
	accts.add(Account{ID: "admin-2", Name: "OtherAdmin", Role: "admin", HasPassword: true})
	accts.add(Account{ID: "member-pw", Name: "Ion", Role: "member", HasPassword: true})
	accts.add(Account{ID: "member-pk", Name: "Ana", Role: "member", HasPasskey: true})
	accts.add(Account{ID: "member-nopw", Name: "Maria", Role: "member"})

	mgr, err := NewManager(accts, &fakeVerifier{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := mgr.RegisterProvider("tailscale", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatalf("RegisterProvider: %v", err)
	}
	if err := mgr.SetProviderPolicy(ctx, "admin-1", "tailscale", true, PolicyRefuse); err != nil {
		t.Fatalf("SetProviderPolicy: %v", err)
	}

	// KindNameOnly can NEVER be linked.
	if _, err := mgr.LinkIdentity(ctx, LinkInput{
		ActorAccountID:  "admin-1",
		TargetAccountID: "member-nopw",
		Peer:            PeerIdentity{ProviderID: "tailscale", Kind: KindNameOnly, PermanentID: "maria@example.com"},
	}); !errors.Is(err, ErrNameOnlyIdentity) {
		t.Fatalf("LinkIdentity(KindNameOnly) err = %v, want ErrNameOnlyIdentity", err)
	}

	// Admin-2 CANNOT link an identity to Admin-1.
	if _, err := mgr.LinkIdentity(ctx, LinkInput{
		ActorAccountID:     "admin-2",
		TargetAccountID:    "admin-1",
		CredentialVerified: true,
		Peer:               PeerIdentity{ProviderID: "tailscale", Kind: KindUser, PermanentID: "ts-admin", Realm: "tailscale"},
	}); !errors.Is(err, ErrAdminSelfLinkOnly) {
		t.Fatalf("other admin linking admin err = %v, want ErrAdminSelfLinkOnly", err)
	}

	// Admin-1 CANNOT link themselves without credential proof.
	if _, err := mgr.LinkIdentity(ctx, LinkInput{
		ActorAccountID:     "admin-1",
		TargetAccountID:    "admin-1",
		CredentialVerified: false,
		Peer:               PeerIdentity{ProviderID: "tailscale", Kind: KindUser, PermanentID: "ts-admin", Realm: "tailscale"},
	}); !errors.Is(err, ErrPasswordProofRequired) {
		t.Fatalf("admin self-link without proof err = %v, want ErrPasswordProofRequired", err)
	}

	// Admin-1 CAN link themselves with credential proof.
	if _, err := mgr.LinkIdentity(ctx, LinkInput{
		ActorAccountID:     "admin-1",
		TargetAccountID:    "admin-1",
		CredentialVerified: true,
		Peer:               PeerIdentity{ProviderID: "tailscale", Kind: KindUser, PermanentID: "ts-admin", Realm: "tailscale"},
	}); err != nil {
		t.Fatalf("admin self-link with proof: %v", err)
	}

	// Admin CANNOT link to passworded OR passkey-only member without owner proof!
	for _, targetID := range []string{"member-pw", "member-pk"} {
		if _, err := mgr.LinkIdentity(ctx, LinkInput{
			ActorAccountID:     "admin-1",
			TargetAccountID:    targetID,
			CredentialVerified: true,
			Peer:               PeerIdentity{ProviderID: "tailscale", Kind: KindUser, PermanentID: "ts-" + targetID, Realm: "tailscale"},
		}); !errors.Is(err, ErrPasswordProofRequired) {
			t.Fatalf("admin linking %s err = %v, want ErrPasswordProofRequired", targetID, err)
		}
	}

	// Passkey-only member CAN link themselves with credential proof.
	if _, err := mgr.LinkIdentity(ctx, LinkInput{
		ActorAccountID:     "member-pk",
		TargetAccountID:    "member-pk",
		CredentialVerified: true,
		Peer:               PeerIdentity{ProviderID: "tailscale", Kind: KindUser, PermanentID: "ts-ana", Realm: "tailscale"},
	}); err != nil {
		t.Fatalf("passkey member self-link: %v", err)
	}

	// Admin CAN link a KindDevice to a passwordless member, and that device CAN then sign in!
	devPeer := PeerIdentity{ProviderID: "tailscale", Kind: KindDevice, PermanentID: "dev-phone-1", Realm: "tailscale", DisplayName: "Maria Phone"}
	if _, err := mgr.LinkIdentity(ctx, LinkInput{
		ActorAccountID:  "admin-1",
		TargetAccountID: "member-nopw",
		Peer:            devPeer,
	}); err != nil {
		t.Fatalf("admin link device: %v", err)
	}
	if _, err := mgr.SignIn(ctx, devPeer, "ref-dev-1"); err != nil {
		t.Fatalf("linked KindDevice SignIn: %v", err)
	}

	// Passwordless member CANNOT remove their last active auth method.
	if err := mgr.UnlinkOwnIdentity(ctx, "member-nopw", "tailscale", "dev-phone-1"); !errors.Is(err, ErrLastAuthMethod) {
		t.Fatalf("UnlinkOwnIdentity last method err = %v, want ErrLastAuthMethod", err)
	}

	// Passwordless member CANNOT add local auth until a real admin allows it.
	if err := mgr.CanAddLocalAuth(ctx, "member-nopw"); !errors.Is(err, ErrLocalAuthNotAllowed) {
		t.Fatalf("CanAddLocalAuth err = %v, want ErrLocalAuthNotAllowed", err)
	}
	if err := mgr.AdminSetAllowLocalAuth(ctx, "member-pw", "member-nopw", true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member SetAllowLocalAuth err = %v, want ErrForbidden", err)
	}
	if err := mgr.AdminSetAllowLocalAuth(ctx, "admin-1", "member-nopw", true); err != nil {
		t.Fatalf("AdminSetAllowLocalAuth: %v", err)
	}
	if err := mgr.CanAddLocalAuth(ctx, "member-nopw"); err != nil {
		t.Fatalf("CanAddLocalAuth after admin allow: %v", err)
	}
}

func TestPendingQueueCapBlocklistOverridesAllowAndRomanianNameDedup(t *testing.T) {
	ctx := context.Background()
	accts := newFakeAccounts()
	accts.add(Account{ID: "admin-1", Name: "Vlad", Role: "admin", HasPassword: true})
	accts.add(Account{ID: "existing-stefan", Name: "Ștefan", Role: "member", HasPassword: true})

	mgr, err := NewManager(accts, &fakeVerifier{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := mgr.RegisterProvider("tailscale", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatalf("RegisterProvider: %v", err)
	}
	if err := mgr.SetProviderPolicy(ctx, "admin-1", "tailscale", true, PolicyAsk); err != nil {
		t.Fatalf("SetProviderPolicy: %v", err)
	}

	// Fill queue to MaxPendingRequests (20).
	for i := 1; i <= MaxPendingRequests; i++ {
		_, err := mgr.SignIn(ctx, PeerIdentity{
			ProviderID:  "tailscale",
			Kind:        KindUser,
			PermanentID: fmt.Sprintf("ts-pending-%d", i),
			Realm:       "tailscale",
			DisplayName: fmt.Sprintf("Guest %d", i),
			Address:     fmt.Sprintf("guest%d@example.com", i),
		}, "ref")
		if !errors.Is(err, ErrPendingApproval) {
			t.Fatalf("pending #%d err = %v, want ErrPendingApproval", i, err)
		}
	}
	// 21st distinct peer MUST hit ErrPendingQueueFull.
	if _, err := mgr.SignIn(ctx, PeerIdentity{
		ProviderID:  "tailscale",
		Kind:        KindUser,
		PermanentID: "ts-pending-21",
		Realm:       "tailscale",
		DisplayName: "Overflow",
	}, "ref"); !errors.Is(err, ErrPendingQueueFull) {
		t.Fatalf("21st pending err = %v, want ErrPendingQueueFull", err)
	}

	// Non-admin CANNOT refuse or approve pending requests.
	reqs := mgr.ListPendingRequests()
	if err := mgr.RefusePendingRequest(ctx, "existing-stefan", reqs[0].ID, "nope"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member RefusePendingRequest err = %v, want ErrForbidden", err)
	}

	// Admin refuses pending-1.
	if err := mgr.RefusePendingRequest(ctx, "admin-1", reqs[0].ID, "not invited"); err != nil {
		t.Fatalf("RefusePendingRequest: %v", err)
	}

	// Switch policy to PolicyAllow ("Let them in").
	if err := mgr.SetProviderPolicy(ctx, "admin-1", "tailscale", true, PolicyAllow); err != nil {
		t.Fatalf("SetProviderPolicy(allow): %v", err)
	}

	// Refused peer MUST STILL BE BLOCKED even under PolicyAllow!
	if _, err := mgr.SignIn(ctx, PeerIdentity{
		ProviderID:  "tailscale",
		Kind:        KindUser,
		PermanentID: reqs[0].PermanentID,
		Realm:       "tailscale",
		DisplayName: "Guest 1",
	}, "ref"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("refused peer under PolicyAllow err = %v, want ErrBlocked", err)
	}

	// Romanian cedilla Ştefan must collide with comma-below Ștefan (SameLetters) and deduplicate to "Ştefan 2"!
	out, err := mgr.SignIn(ctx, PeerIdentity{
		ProviderID:  "tailscale",
		Kind:        KindUser,
		PermanentID: "ts-new-stefan",
		Realm:       "tailscale",
		DisplayName: "Ştefan\u00a0\u202e", // NBSP + BiDi RLO
	}, "ref-stefan2")
	if err != nil {
		t.Fatalf("SignIn(PolicyAllow): %v", err)
	}
	if out.Account.Name != "Ştefan 2" || out.Account.Role != "member" {
		t.Fatalf("created account = %+v, want Name='Ştefan 2' Role='member'", out.Account)
	}

	// Admin removes the linked identity: stays blocked under PolicyAllow until unblocked.
	if err := mgr.AdminRemoveIdentity(ctx, "admin-1", "tailscale", "ts-new-stefan", "revoked"); err != nil {
		t.Fatalf("AdminRemoveIdentity: %v", err)
	}
	if _, err := mgr.SignIn(ctx, PeerIdentity{
		ProviderID:  "tailscale",
		Kind:        KindUser,
		PermanentID: "ts-new-stefan",
		Realm:       "tailscale",
		DisplayName: "Stefan",
	}, "ref-stefan2"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("admin-removed peer under PolicyAllow err = %v, want ErrBlocked", err)
	}
	if err := mgr.UnblockPeer(ctx, "admin-1", "tailscale", "ts-new-stefan"); err != nil {
		t.Fatalf("UnblockPeer: %v", err)
	}
	if _, err := mgr.SignIn(ctx, PeerIdentity{
		ProviderID:  "tailscale",
		Kind:        KindUser,
		PermanentID: "ts-new-stefan",
		Realm:       "tailscale",
		DisplayName: "Stefan",
	}, "ref-stefan2"); err != nil {
		t.Fatalf("SignIn after UnblockPeer: %v", err)
	}
}

func TestPinnedSessionKindCheckActiveReverifyAndCancelSafety(t *testing.T) {
	ctx := context.Background()
	accts := newFakeAccounts()
	accts.add(Account{ID: "admin-1", Name: "Vlad", Role: "admin", HasPassword: true})
	accts.add(Account{ID: "member-1", Name: "Maria", Role: "member"})

	mariaPeer := PeerIdentity{
		ProviderID:  "tailscale",
		Kind:        KindUser,
		PermanentID: "ts-maria",
		Realm:       "tailscale",
		DisplayName: "Maria",
	}
	verifier := &fakeVerifier{
		peers: map[string]PeerIdentity{"tailscale:ref-1": mariaPeer},
		delay: 30 * time.Millisecond,
	}

	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		revMu   sync.Mutex
		revoked []string
	)
	mgr, err := NewManager(accts, verifier,
		WithClock(func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}),
		WithSessionsRevoked(func(ids []string) {
			revMu.Lock()
			revoked = append(revoked, ids...)
			revMu.Unlock()
		}),
	)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := mgr.RegisterProvider("tailscale", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatalf("RegisterProvider: %v", err)
	}
	if err := mgr.SetProviderPolicy(ctx, "admin-1", "tailscale", true, PolicyRefuse); err != nil {
		t.Fatalf("SetProviderPolicy: %v", err)
	}
	if _, err := mgr.LinkIdentity(ctx, LinkInput{
		ActorAccountID:  "admin-1",
		TargetAccountID: "member-1",
		Peer:            mariaPeer,
	}); err != nil {
		t.Fatalf("LinkIdentity: %v", err)
	}

	out, err := mgr.SignIn(ctx, mariaPeer, "ref-1")
	if err != nil {
		t.Fatalf("SignIn: %v", err)
	}
	tok := out.SessionToken.Token

	// Wrong kind (KindNameOnly or KindDevice with same PermanentID) MUST be rejected!
	nameOnlyPeer := mariaPeer
	nameOnlyPeer.Kind = KindNameOnly
	if _, err := mgr.ValidateSession(ctx, tok, nameOnlyPeer, "ref-1"); !errors.Is(err, ErrSessionProviderMismatch) {
		t.Fatalf("ValidateSession(KindNameOnly) err = %v, want ErrSessionProviderMismatch", err)
	}
	devicePeer := mariaPeer
	devicePeer.Kind = KindDevice
	if _, err := mgr.ValidateSession(ctx, tok, devicePeer, "ref-1"); !errors.Is(err, ErrSessionProviderMismatch) {
		t.Fatalf("ValidateSession(KindDevice) err = %v, want ErrSessionProviderMismatch", err)
	}

	// Advance past 1 minute: aborted caller ctx MUST NOT revoke healthy session,
	// and concurrent requests coalesce into 1 IdentifyPeer RPC!
	clockMu.Lock()
	now = now.Add(65 * time.Second)
	clockMu.Unlock()

	shortCtx, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)
	var canceledErr, healthyErr error
	go func() {
		defer wg.Done()
		_, canceledErr = mgr.ValidateSession(shortCtx, tok, mariaPeer, "ref-1")
	}()
	go func() {
		defer wg.Done()
		_, healthyErr = mgr.ValidateSession(ctx, tok, mariaPeer, "ref-1")
	}()
	wg.Wait()

	if !errors.Is(canceledErr, context.DeadlineExceeded) {
		t.Fatalf("shortCtx ValidateSession err = %v, want context.DeadlineExceeded", canceledErr)
	}
	if healthyErr != nil {
		t.Fatalf("healthy ValidateSession err = %v, want nil", healthyErr)
	}
	if verifier.calls.Load() != 1 {
		t.Fatalf("expected 1 coalesced IdentifyPeer call, got %d", verifier.calls.Load())
	}

	// Now revoke share at provider and trigger background ReverifyDueSessions (for idle SSE streams!).
	verifier.mu.Lock()
	delete(verifier.peers, "tailscale:ref-1")
	verifier.delay = 0
	verifier.mu.Unlock()

	clockMu.Lock()
	now = now.Add(65 * time.Second)
	clockMu.Unlock()

	if err := mgr.ReverifyDueSessions(ctx); err != nil {
		t.Fatalf("ReverifyDueSessions: %v", err)
	}
	revMu.Lock()
	gotRev := append([]string(nil), revoked...)
	revMu.Unlock()
	if len(gotRev) != 1 || gotRev[0] != out.SessionToken.Session.ID {
		t.Fatalf("expected background ReverifyDueSessions to revoke idle live session, got %v", gotRev)
	}

	// Re-add peer, sign in again, then delete the account from AccountDirectory:
	// background ReverifyDueSessions MUST revoke the session of the deleted account.
	verifier.mu.Lock()
	verifier.peers["tailscale:ref-1"] = mariaPeer
	verifier.mu.Unlock()
	out2, err := mgr.SignIn(ctx, mariaPeer, "ref-1")
	if err != nil {
		t.Fatalf("second SignIn: %v", err)
	}
	accts.remove("member-1")
	clockMu.Lock()
	now = now.Add(65 * time.Second)
	clockMu.Unlock()
	if err := mgr.ReverifyDueSessions(ctx); err != nil {
		t.Fatalf("ReverifyDueSessions after account delete: %v", err)
	}
	if _, err := mgr.ValidateSession(ctx, out2.SessionToken.Token, mariaPeer, "ref-1"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("ValidateSession after account delete err = %v, want ErrSessionInvalid", err)
	}
}

func TestConcurrentPolicyAllowSignInCreatesSingleAccount(t *testing.T) {
	ctx := context.Background()
	accts := newFakeAccounts()
	accts.add(Account{ID: "admin-1", Name: "Vlad", Role: "admin", HasPassword: true})

	mgr, err := NewManager(accts, &fakeVerifier{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := mgr.RegisterProvider("tailscale", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatalf("RegisterProvider: %v", err)
	}
	if err := mgr.SetProviderPolicy(ctx, "admin-1", "tailscale", true, PolicyAllow); err != nil {
		t.Fatalf("SetProviderPolicy: %v", err)
	}

	peer := PeerIdentity{
		ProviderID:  "tailscale",
		Kind:        KindUser,
		PermanentID: "ts-parallel-1",
		Realm:       "tailscale",
		DisplayName: "Elena",
	}

	const workers = 16
	var wg sync.WaitGroup
	acctIDs := make([]string, workers)
	errs := make([]error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			out, err := mgr.SignIn(ctx, peer, "ref-elena")
			errs[idx] = err
			if err == nil {
				acctIDs[idx] = out.Account.ID
			}
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d err = %v", i, err)
		}
		if acctIDs[i] != acctIDs[0] {
			t.Fatalf("worker %d got account %s, want %s", i, acctIDs[i], acctIDs[0])
		}
	}
	accts.mu.Lock()
	created := accts.created
	accts.mu.Unlock()
	if created != 1 {
		t.Fatalf("expected exactly 1 account created under concurrent PolicyAllow sign-ins, got %d", created)
	}
}

func TestRealmAndMustMatchDanger1AndDanger3(t *testing.T) {
	ctx := context.Background()
	accts := newFakeAccounts()
	accts.add(Account{ID: "admin-1", Name: "Vlad", Role: "admin", HasPassword: true})
	accts.add(Account{ID: "admin-2", Name: "Admin2", Role: "admin", HasPassword: true})
	accts.add(Account{ID: "member-1", Name: "Maria", Role: "member"})

	hsMaria := PeerIdentity{
		ProviderID:  "headscale",
		Kind:        KindUser,
		PermanentID: "1",
		Realm:       "hs:pub1:node1",
		MustMatch:   "maria",
		DisplayName: "Maria",
	}
	verifier := &fakeVerifier{
		peers: map[string]PeerIdentity{"headscale:ref-hs": hsMaria},
	}
	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
		revMu   sync.Mutex
		revoked []string
	)
	mgr, err := NewManager(accts, verifier,
		WithClock(func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}),
		WithSessionsRevoked(func(ids []string) {
			revMu.Lock()
			revoked = append(revoked, ids...)
			revMu.Unlock()
		}),
	)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := mgr.RegisterProvider("headscale", "11112222333344445555666677778888"); err != nil {
		t.Fatalf("RegisterProvider: %v", err)
	}
	if err := mgr.SetProviderPolicy(ctx, "admin-1", "headscale", true, PolicyRefuse); err != nil {
		t.Fatalf("SetProviderPolicy: %v", err)
	}

	// TOFU immunity: a refused SignIn BEFORE ObserveProviderRealm MUST NOT pin trustedRealm!
	if _, err := mgr.SignIn(ctx, PeerIdentity{
		ProviderID: "headscale", Kind: KindUser, PermanentID: "99", Realm: "hs:attacker", DisplayName: "Stranger",
	}, "ref-stranger"); !errors.Is(err, ErrRefused) {
		t.Fatalf("unlinked refuse err = %v, want ErrRefused", err)
	}
	if st, err := mgr.ProviderRealm("headscale"); err != nil || st.TrustedRealm != "" {
		t.Fatalf("refused SignIn pinned TrustedRealm = %q, want empty", st.TrustedRealm)
	}

	// Danger 3: zero IDs (including all-zero WireGuard key, 0x0, -0), email/fullwidth @,
	// NFD vs NFC DisplayName, >64-rune DisplayName, and mutable Address matching PermanentID.
	longName := strings.Repeat("a", 70)
	badPeers := []PeerIdentity{
		{ProviderID: "headscale", Kind: KindUser, PermanentID: "0", Realm: "hs:pub1:node1"},
		{ProviderID: "headscale", Kind: KindUser, PermanentID: "-0", Realm: "hs:pub1:node1"},
		{ProviderID: "headscale", Kind: KindUser, PermanentID: "0x0", Realm: "hs:pub1:node1"},
		{ProviderID: "headscale", Kind: KindUser, PermanentID: "00000000-0000-0000-0000-000000000000", Realm: "hs:pub1:node1"},
		{ProviderID: "headscale", Kind: KindDevice, PermanentID: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", Realm: "hs:pub1:node1"},
		{ProviderID: "headscale", Kind: KindUser, PermanentID: "maria@example.com", Realm: "hs:pub1:node1", DisplayName: "Maria"},
		{ProviderID: "headscale", Kind: KindUser, PermanentID: "maria\uff20example.com", Realm: "hs:pub1:node1", DisplayName: "Maria"},
		{ProviderID: "headscale", Kind: KindUser, PermanentID: "Jose\u0301", Realm: "hs:pub1:node1", DisplayName: "Jos\u00e9"},
		{ProviderID: "headscale", Kind: KindUser, PermanentID: longName, Realm: "hs:pub1:node1", DisplayName: longName},
		{ProviderID: "headscale", Kind: KindUser, PermanentID: "maria.popescu", Realm: "hs:pub1:node1", Address: "maria.popescu", DisplayName: "Maria Popescu"},
	}
	for _, bp := range badPeers {
		if _, err := mgr.LinkIdentity(ctx, LinkInput{ActorAccountID: "admin-1", TargetAccountID: "member-1", Peer: bp}); !errors.Is(err, ErrInvalidPeer) {
			t.Fatalf("LinkIdentity(%+v) err = %v, want ErrInvalidPeer", bp, err)
		}
	}
	noRealm := hsMaria
	noRealm.Realm = ""
	if _, err := mgr.LinkIdentity(ctx, LinkInput{ActorAccountID: "admin-1", TargetAccountID: "member-1", Peer: noRealm}); !errors.Is(err, ErrRealmRequired) {
		t.Fatalf("empty realm LinkIdentity err = %v, want ErrRealmRequired", err)
	}

	// Link Maria (member) and Vlad (admin-1) on realm hs:pub1:node1.
	if _, err := mgr.LinkIdentity(ctx, LinkInput{ActorAccountID: "admin-1", TargetAccountID: "member-1", Peer: hsMaria}); err != nil {
		t.Fatalf("LinkIdentity(hsMaria): %v", err)
	}
	hsAdmin := PeerIdentity{ProviderID: "headscale", Kind: KindUser, PermanentID: "2", Realm: "hs:pub1:node1", MustMatch: "vlad", DisplayName: "Vlad"}
	if _, err := mgr.LinkIdentity(ctx, LinkInput{ActorAccountID: "admin-1", TargetAccountID: "admin-1", CredentialVerified: true, Peer: hsAdmin}); err != nil {
		t.Fatalf("LinkIdentity(hsAdmin): %v", err)
	}

	// ConfirmIdentityMustMatch MUST enforce admin-self-only + credentialVerified for admin accounts!
	if err := mgr.ConfirmIdentityMustMatch(ctx, "admin-2", "headscale", "2", "attacker", true); !errors.Is(err, ErrAdminSelfLinkOnly) {
		t.Fatalf("other admin ConfirmIdentityMustMatch on admin err = %v, want ErrAdminSelfLinkOnly", err)
	}
	if err := mgr.ConfirmIdentityMustMatch(ctx, "admin-1", "headscale", "2", "vlad2", false); !errors.Is(err, ErrPasswordProofRequired) {
		t.Fatalf("admin ConfirmIdentityMustMatch without proof err = %v, want ErrPasswordProofRequired", err)
	}

	// Sign in Maria, then test symmetric MustMatch mismatch ("ion" AND empty "") revoking active session.
	out, err := mgr.SignIn(ctx, hsMaria, "ref-hs")
	if err != nil {
		t.Fatalf("SignIn(hsMaria): %v", err)
	}
	hsIon := hsMaria
	hsIon.MustMatch = "ion"
	if _, err := mgr.SignIn(ctx, hsIon, "ref-hs"); !errors.Is(err, ErrMustMatchChanged) {
		t.Fatalf("SignIn(must_match changed) err = %v, want ErrMustMatchChanged", err)
	}
	// SignIn's MustMatch detection MUST have revoked out immediately!
	if _, err := mgr.ValidateSession(ctx, out.SessionToken.Token, hsMaria, "ref-hs"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("ValidateSession after SignIn must_match revocation err = %v, want ErrSessionInvalid", err)
	}

	// Re-sign-in and test ReverifyDueSessions catching a MustMatch change on background re-verify!
	out2, err := mgr.SignIn(ctx, hsMaria, "ref-hs")
	if err != nil {
		t.Fatalf("SignIn(2): %v", err)
	}
	verifier.mu.Lock()
	verifier.peers["headscale:ref-hs"] = hsIon
	verifier.mu.Unlock()
	clockMu.Lock()
	now = now.Add(65 * time.Second)
	clockMu.Unlock()
	if err := mgr.ReverifyDueSessions(ctx); err != nil {
		t.Fatalf("ReverifyDueSessions: %v", err)
	}
	if _, err := mgr.ValidateSession(ctx, out2.SessionToken.Token, hsMaria, "ref-hs"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("background reverify did not revoke session on must_match change: %v", err)
	}
	verifier.mu.Lock()
	verifier.peers["headscale:ref-hs"] = hsMaria
	verifier.mu.Unlock()

	// Empty realm disconnect clears currentRealm & revokes sessions, but reconnecting to SAME realm recovers cleanly!
	out3, err := mgr.SignIn(ctx, hsMaria, "ref-hs")
	if err != nil {
		t.Fatalf("SignIn(3): %v", err)
	}
	if err := mgr.ObserveProviderRealm("headscale", ""); !errors.Is(err, ErrRealmRequired) {
		t.Fatalf("ObserveProviderRealm(empty) err = %v, want ErrRealmRequired", err)
	}
	if _, err := mgr.ValidateSession(ctx, out3.SessionToken.Token, hsMaria, "ref-hs"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("disconnect did not revoke session: %v", err)
	}
	if err := mgr.ObserveProviderRealm("headscale", "hs:pub1:node1"); err != nil {
		t.Fatalf("reconnect same realm err = %v", err)
	}
	if _, err := mgr.SignIn(ctx, hsMaria, "ref-hs"); err != nil {
		t.Fatalf("SignIn after reconnect same realm: %v", err)
	}

	// Queue a PolicyAsk pending request on hs:pub1:node1, verify MustMatch change rotates reqID,
	// then switch realm hs:pub1 -> hs:pub2 -> hs:pub1 (oscillation stays sticky!).
	if err := mgr.SetProviderPolicy(ctx, "admin-1", "headscale", true, PolicyAsk); err != nil {
		t.Fatalf("SetProviderPolicy(Ask): %v", err)
	}
	_, _ = mgr.SignIn(ctx, PeerIdentity{ProviderID: "headscale", Kind: KindUser, PermanentID: "5", Realm: "hs:pub1:node1", MustMatch: "alice", DisplayName: "Alice"}, "ref-5")
	reqA := mgr.ListPendingRequests()[0]
	_, _ = mgr.SignIn(ctx, PeerIdentity{ProviderID: "headscale", Kind: KindUser, PermanentID: "5", Realm: "hs:pub1:node1", MustMatch: "bob", DisplayName: "Bob"}, "ref-5")
	reqB := mgr.ListPendingRequests()[0]
	if reqB.ID == reqA.ID || reqB.MustMatch != "bob" {
		t.Fatalf("pending request did not rotate ID/MustMatch on swap: before=%+v after=%+v", reqA, reqB)
	}

	if err := mgr.ObserveProviderRealm("headscale", "hs:pub2:node2"); err != nil {
		t.Fatalf("ObserveProviderRealm(pub2): %v", err)
	}
	// Oscillation back to pub1 MUST keep realmPendingConfirm sticky!
	if err := mgr.ObserveProviderRealm("headscale", "hs:pub1:node1"); err != nil {
		t.Fatalf("ObserveProviderRealm(oscillate): %v", err)
	}
	if _, err := mgr.SignIn(ctx, hsMaria, "ref-hs"); !errors.Is(err, ErrRealmChanged) {
		t.Fatalf("oscillation bypassed realm confirmation: %v", err)
	}
	// Approving stale pending request while realmPendingConfirm MUST fail without creating an orphan account!
	accts.mu.Lock()
	createdBefore := accts.created
	accts.mu.Unlock()
	if _, _, err := mgr.ApprovePendingRequest(ctx, "admin-1", reqB.ID, ""); !errors.Is(err, ErrRealmChanged) {
		t.Fatalf("ApprovePendingRequest during realm change err = %v, want ErrRealmChanged", err)
	}
	accts.mu.Lock()
	if accts.created != createdBefore {
		t.Fatalf("ApprovePendingRequest leaked orphan account during realm change!")
	}
	accts.mu.Unlock()

	// Admin confirms hs:pub2:node2 -> purges old pending requests, carries over MustMatch pin!
	_ = mgr.ObserveProviderRealm("headscale", "hs:pub2:node2")
	if err := mgr.ConfirmProviderRealm(ctx, "admin-1", "headscale", "hs:pub2:node2"); err != nil {
		t.Fatalf("ConfirmProviderRealm: %v", err)
	}
	if len(mgr.ListPendingRequests()) != 0 {
		t.Fatalf("ConfirmProviderRealm did not purge stale pending requests!")
	}
	hsMariaNew := hsMaria
	hsMariaNew.Realm = "hs:pub2:node2"
	hsIonNew := hsMariaNew
	hsIonNew.MustMatch = "ion"
	if _, err := mgr.SignIn(ctx, hsIonNew, "ref-hs"); !errors.Is(err, ErrMustMatchChanged) {
		t.Fatalf("post-ConfirmProviderRealm must_match pin lost! got %v, want ErrMustMatchChanged", err)
	}
	if _, err := mgr.SignIn(ctx, hsMariaNew, "ref-hs"); err != nil {
		t.Fatalf("SignIn after ConfirmProviderRealm: %v", err)
	}
	// Admin confirms renamed Headscale login on member account.
	if err := mgr.ConfirmIdentityMustMatch(ctx, "admin-1", "headscale", "1", "maria-new", false); err != nil {
		t.Fatalf("ConfirmIdentityMustMatch: %v", err)
	}
	hsRenamed := hsMariaNew
	hsRenamed.MustMatch = "maria-new"
	if _, err := mgr.SignIn(ctx, hsRenamed, "ref-hs"); err != nil {
		t.Fatalf("SignIn after ConfirmIdentityMustMatch: %v", err)
	}
	revMu.Lock()
	if len(revoked) < 3 {
		t.Fatalf("expected >= 3 session revocations, got %v", revoked)
	}
	revMu.Unlock()
}
