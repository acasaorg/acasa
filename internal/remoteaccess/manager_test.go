package remoteaccess

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestRealmPinningMustMatchCarryoverAndDanger3(t *testing.T) {
	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	m := NewManager(func() time.Time { return now })
	admin, err := NewAdminProof("admin-1")
	if err != nil {
		t.Fatalf("NewAdminProof: %v", err)
	}

	if err := m.RegisterProvider(Capabilities{
		Provider:         "headscale",
		SharesSingleApps: true,
		BestIdentity:     KindUser,
		Audiences:        []Audience{AudiencePrivate},
		Protocols:        []Protocol{ProtocolHTTP, ProtocolTCP},
	}); err != nil {
		t.Fatalf("RegisterProvider: %v", err)
	}

	httpPub, err := m.Publish(admin, "headscale", "immich", "photos", ProtocolHTTP, 0, AudiencePrivate, false)
	if err != nil {
		t.Fatalf("Publish HTTP: %v", err)
	}
	tcpPub, err := m.Publish(admin, "headscale", "syncthing", "sync", ProtocolTCP, 22000, AudiencePrivate, false)
	if err != nil {
		t.Fatalf("Publish TCP: %v", err)
	}
	// Duplicate name and duplicate TCP port MUST fail.
	if _, err := m.Publish(admin, "headscale", "nextcloud", "photos", ProtocolHTTP, 0, AudiencePrivate, false); !errors.Is(err, ErrInvalidPublication) {
		t.Fatalf("duplicate pub name err = %v, want ErrInvalidPublication", err)
	}
	if _, err := m.Publish(admin, "headscale", "other-tcp", "sync2", ProtocolTCP, 22000, AudiencePrivate, false); !errors.Is(err, ErrInvalidPublication) {
		t.Fatalf("duplicate TCP port err = %v, want ErrInvalidPublication", err)
	}
	// Widening reach to unsupported internet audience MUST fail.
	if _, err := m.Publish(admin, "headscale", "immich", "public-photos", ProtocolHTTP, 0, AudienceInternet, true); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("widening audience err = %v, want ErrUnsupportedCapability", err)
	}

	// Empty realm fails closed AND clears currentRealm.
	if err := m.ObserveRealm("headscale", ""); !errors.Is(err, ErrRealmEmpty) {
		t.Fatalf("empty realm err = %v, want ErrRealmEmpty", err)
	}
	if err := m.ObserveRealm("headscale", "hs:pub1:node1"); err != nil {
		t.Fatalf("ObserveRealm(1): %v", err)
	}
	if err := m.PinIdentityMustMatch(admin, "headscale", "hs:pub1:node1", KindUser, "1", "maria"); err != nil {
		t.Fatalf("PinIdentityMustMatch: %v", err)
	}
	// Pinning empty must_match MUST fail.
	if err := m.PinIdentityMustMatch(admin, "headscale", "hs:pub1:node1", KindUser, "1", ""); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("empty must_match pin err = %v, want ErrInvalidIdentity", err)
	}

	// Matching realm + must_match succeeds on HTTP publication and main endpoint.
	if err := m.CheckPeerIdentity("headscale", httpPub.ID, "hs:pub1:node1", KindUser, "1", "maria", "Maria"); err != nil {
		t.Fatalf("CheckPeerIdentity valid: %v", err)
	}
	if err := m.CheckMainEndpointIdentity("headscale", "hs:pub1:node1", KindUser, "1", "maria", "Maria"); err != nil {
		t.Fatalf("CheckMainEndpointIdentity valid: %v", err)
	}
	// Empty publicationID fails closed on CheckPeerIdentity!
	if err := m.CheckPeerIdentity("headscale", "", "hs:pub1:node1", KindUser, "1", "maria", "Maria"); !errors.Is(err, ErrInvalidPublication) {
		t.Fatalf("empty pubID err = %v, want ErrInvalidPublication", err)
	}
	// TCP publication NEVER provides sign-in identity.
	if err := m.CheckPeerIdentity("headscale", tcpPub.ID, "hs:pub1:node1", KindUser, "1", "maria", "Maria"); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("TCP sign-in err = %v, want ErrUnsupportedCapability", err)
	}
	// Danger 3: NAME_ONLY, NONE, email subjects, zero IDs, and display-name subjects MUST fail.
	if err := m.CheckPeerIdentity("headscale", httpPub.ID, "hs:pub1:node1", KindNameOnly, "1", "maria", "Maria"); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("KindNameOnly err = %v, want ErrUnsupportedCapability", err)
	}
	if err := m.CheckPeerIdentity("headscale", httpPub.ID, "hs:pub1:node1", KindUser, "maria@example.com", "maria", "Maria"); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("email subject err = %v, want ErrInvalidIdentity", err)
	}
	if err := m.CheckPeerIdentity("headscale", httpPub.ID, "hs:pub1:node1", KindUser, "00000000-0000-0000-0000-000000000000", "maria", "Maria"); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("nil UUID subject err = %v, want ErrInvalidIdentity", err)
	}
	if err := m.CheckPeerIdentity("headscale", httpPub.ID, "hs:pub1:node1", KindUser, "Maria", "maria", "maria"); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("display-name subject err = %v, want ErrInvalidIdentity", err)
	}

	// Headscale numeric ID "1" reused by a different user ("ion"): MUST fail!
	if err := m.CheckPeerIdentity("headscale", httpPub.ID, "hs:pub1:node1", KindUser, "1", "ion", "Ion"); !errors.Is(err, ErrMustMatchChanged) {
		t.Fatalf("must_match change err = %v, want ErrMustMatchChanged", err)
	}

	// Realm changes to hs:pub2:node2: MUST refuse sign-in even if oscillating back to hs:pub1:node1!
	if err := m.ObserveRealm("headscale", "hs:pub2:node2"); err != nil {
		t.Fatalf("ObserveRealm(2): %v", err)
	}
	if err := m.ObserveRealm("headscale", "hs:pub1:node1"); err != nil {
		t.Fatalf("ObserveRealm oscillate: %v", err)
	}
	if err := m.CheckPeerIdentity("headscale", httpPub.ID, "hs:pub1:node1", KindUser, "1", "maria", "Maria"); !errors.Is(err, ErrRealmChanged) {
		t.Fatalf("sticky realm pending confirm failed: got %v, want ErrRealmChanged", err)
	}
	if err := m.ObserveRealm("headscale", "hs:pub2:node2"); err != nil {
		t.Fatalf("ObserveRealm(2b): %v", err)
	}
	if err := m.ConfirmRealm(admin, "headscale", "hs:wrong"); !errors.Is(err, ErrRealmChanged) {
		t.Fatalf("ConfirmRealm mismatch err = %v, want ErrRealmChanged", err)
	}
	if err := m.ConfirmRealm(admin, "headscale", "hs:pub2:node2"); err != nil {
		t.Fatalf("ConfirmRealm: %v", err)
	}
	// CRITICAL: Existing must_match pin MUST carry over after ConfirmRealm so "ion" is STILL rejected!
	if err := m.CheckPeerIdentity("headscale", httpPub.ID, "hs:pub2:node2", KindUser, "1", "ion", "Ion"); !errors.Is(err, ErrMustMatchChanged) {
		t.Fatalf("post-ConfirmRealm must_match pin lost! got %v, want ErrMustMatchChanged", err)
	}
	if err := m.CheckPeerIdentity("headscale", httpPub.ID, "hs:pub2:node2", KindUser, "1", "maria", "Maria"); err != nil {
		t.Fatalf("CheckPeerIdentity after ConfirmRealm: %v", err)
	}
}

func TestInternetNonIdentityAndSingleAppCapability(t *testing.T) {
	m := NewManager(nil)
	admin, _ := NewAdminProof("admin-1")

	if err := m.RegisterProvider(Capabilities{
		Provider:         "pangolin",
		SharesSingleApps: true,
		ProvidesHTTPS:    true,
		BestIdentity:     KindUser,
		Audiences:        []Audience{AudiencePrivate, AudienceInternet},
		Protocols:        []Protocol{ProtocolHTTP},
	}); err != nil {
		t.Fatalf("RegisterProvider(pangolin): %v", err)
	}
	if err := m.ObserveRealm("pangolin", "pg:org1"); err != nil {
		t.Fatalf("ObserveRealm: %v", err)
	}
	// Internet publication with sharedOutside=false is contradictory and rejected.
	if _, err := m.Publish(admin, "pangolin", "blog", "blog", ProtocolHTTP, 0, AudienceInternet, false); !errors.Is(err, ErrInvalidPublication) {
		t.Fatalf("internet !sharedOutside err = %v, want ErrInvalidPublication", err)
	}
	inetPub, err := m.Publish(admin, "pangolin", "blog", "blog", ProtocolHTTP, 0, AudienceInternet, true)
	if err != nil {
		t.Fatalf("Publish internet: %v", err)
	}
	// Public internet publication NEVER provides sign-in identity!
	if err := m.CheckPeerIdentity("pangolin", inetPub.ID, "pg:org1", KindUser, "usr_123", "", "Maria"); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("internet publication sign-in err = %v, want ErrUnsupportedCapability", err)
	}

	// Provider with SharesSingleApps == false MUST reject Publish!
	if err := m.RegisterProvider(Capabilities{
		Provider:         "whole-only",
		SharesSingleApps: false,
		BestIdentity:     KindUser,
		Audiences:        []Audience{AudiencePrivate},
		Protocols:        []Protocol{ProtocolHTTP},
	}); err != nil {
		t.Fatalf("RegisterProvider(whole-only): %v", err)
	}
	if _, err := m.Publish(admin, "whole-only", "immich", "photos", ProtocolHTTP, 0, AudiencePrivate, false); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("SharesSingleApps=false Publish err = %v, want ErrUnsupportedCapability", err)
	}
}

func TestWireGuardDevicesRetiredNumbersAllowlistAndRestoreFreeze(t *testing.T) {
	m := NewManager(nil)
	admin, _ := NewAdminProof("admin-1")

	if err := m.RegisterProvider(Capabilities{
		Provider:         "wireguard",
		SharesSingleApps: true,
		ManagesDevices:   true,
		BestIdentity:     KindDevice,
		Audiences:        []Audience{AudiencePrivate},
		Protocols:        []Protocol{ProtocolHTTP},
	}); err != nil {
		t.Fatalf("RegisterProvider(wireguard): %v", err)
	}
	if err := m.ObserveRealm("wireguard", "wg:srvpub1"); err != nil {
		t.Fatalf("ObserveRealm: %v", err)
	}

	pubA, err := m.Publish(admin, "wireguard", "immich", "photos", ProtocolHTTP, 0, AudiencePrivate, false)
	if err != nil {
		t.Fatalf("Publish A: %v", err)
	}
	pubB, err := m.Publish(admin, "wireguard", "jellyfin", "movies", ProtocolHTTP, 0, AudiencePrivate, false)
	if err != nil {
		t.Fatalf("Publish B: %v", err)
	}

	// AddDevice with unreserved number MUST fail!
	if _, err := m.AddDevice(admin, "wireguard", "wg-unreserved", 42, "Unreserved"); !errors.Is(err, ErrInvalidDevice) {
		t.Fatalf("unreserved AddDevice err = %v, want ErrInvalidDevice", err)
	}

	n1, err := m.AllocateDeviceNumber(admin, "wireguard")
	if err != nil || n1 != 2 {
		t.Fatalf("AllocateDeviceNumber(1) = %d, %v", n1, err)
	}
	n2, err := m.AllocateDeviceNumber(admin, "wireguard")
	if err != nil || n2 != 3 {
		t.Fatalf("AllocateDeviceNumber(2) = %d, %v", n2, err)
	}
	if _, err := m.AddDevice(admin, "wireguard", "wg-key-phone", n1, "Maria phone"); err != nil {
		t.Fatalf("AddDevice(phone): %v", err)
	}
	if _, err := m.AddDevice(admin, "wireguard", "wg-key-laptop", n2, "Stolen laptop"); err != nil {
		t.Fatalf("AddDevice(laptop): %v", err)
	}

	// Device starts with ZERO publications: CheckPeerIdentity MUST deny until granted!
	if err := m.CheckPeerIdentity("wireguard", pubA.ID, "wg:srvpub1", KindDevice, "wg-key-phone", "", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("ungranted pub CheckPeerIdentity err = %v, want ErrForbidden", err)
	}
	if err := m.SetDevicePublications(admin, "wireguard", "wg-key-phone", []string{pubA.ID}); err != nil {
		t.Fatalf("SetDevicePublications: %v", err)
	}
	if err := m.CheckPeerIdentity("wireguard", pubA.ID, "wg:srvpub1", KindDevice, "wg-key-phone", "", ""); err != nil {
		t.Fatalf("granted pubA CheckPeerIdentity failed: %v", err)
	}
	if err := m.CheckPeerIdentity("wireguard", pubB.ID, "wg:srvpub1", KindDevice, "wg-key-phone", "", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("ungranted pubB CheckPeerIdentity err = %v, want ErrForbidden", err)
	}

	// RemoveDevice permanently retires number 3: attempting to reuse number 3 MUST fail!
	if err := m.RemoveDevice(admin, "wireguard", "wg-key-laptop"); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
	if _, err := m.AddDevice(admin, "wireguard", "wg-attacker", n2, "Reused"); !errors.Is(err, ErrInvalidDevice) {
		t.Fatalf("reusing retired number err = %v, want ErrInvalidDevice", err)
	}
	if err := m.CheckPeerIdentity("wireguard", pubA.ID, "wg:srvpub1", KindDevice, "wg-key-laptop", "", ""); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("removed device CheckPeerIdentity err = %v, want ErrDeviceNotFound", err)
	}

	// Add laptop2, snapshot, and restore into a fresh Manager with atomic freeze!
	n3, _ := m.AllocateDeviceNumber(admin, "wireguard")
	if _, err := m.AddDevice(admin, "wireguard", "wg-key-old-tablet", n3, "Old tablet"); err != nil {
		t.Fatalf("AddDevice(tablet): %v", err)
	}
	snap, err := m.SnapshotProvider("wireguard")
	if err != nil {
		t.Fatalf("SnapshotProvider: %v", err)
	}

	m2 := NewManager(nil)
	if err := m2.RestoreProvider(snap, true); err != nil {
		t.Fatalf("RestoreProvider: %v", err)
	}
	// Frozen: EffectiveDevices MUST be empty AND CheckPeerIdentity MUST refuse with ErrRestoreFreezeActive!
	eff, err := m2.EffectiveDevices("wireguard")
	if err != nil || len(eff) != 0 {
		t.Fatalf("frozen EffectiveDevices = %+v, err=%v; want empty", eff, err)
	}
	if err := m2.CheckPeerIdentity("wireguard", pubA.ID, "wg:srvpub1", KindDevice, "wg-key-phone", "", ""); !errors.Is(err, ErrRestoreFreezeActive) {
		t.Fatalf("frozen CheckPeerIdentity err = %v, want ErrRestoreFreezeActive", err)
	}
	// Typo in approvedSubjects MUST fail without deleting valid devices!
	if _, err := m2.ConfirmRestoredDevices(admin, "wireguard", []string{"wg-key-phnoe"}); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("typo ConfirmRestoredDevices err = %v, want ErrDeviceNotFound", err)
	}
	// Valid confirmation keeps only phone and returns removed tablet subject.
	removed, err := m2.ConfirmRestoredDevices(admin, "wireguard", []string{"wg-key-phone"})
	if err != nil || !slices.Equal(removed, []string{"wg-key-old-tablet"}) {
		t.Fatalf("ConfirmRestoredDevices = %v, %v; want [wg-key-old-tablet]", removed, err)
	}
	// Calling ConfirmRestoredDevices again outside freeze MUST fail.
	if _, err := m2.ConfirmRestoredDevices(admin, "wireguard", []string{"wg-key-phone"}); !errors.Is(err, ErrRestoreFreezeNotActive) {
		t.Fatalf("second ConfirmRestoredDevices err = %v, want ErrRestoreFreezeNotActive", err)
	}
	eff, err = m2.EffectiveDevices("wireguard")
	if err != nil || len(eff) != 1 || eff[0].Subject != "wg-key-phone" {
		t.Fatalf("post-confirm EffectiveDevices = %+v, err=%v", eff, err)
	}
	// Unpublish removes pubA from phone's allowlist and retires its ID.
	if err := m2.Unpublish(admin, "wireguard", pubA.ID); err != nil {
		t.Fatalf("Unpublish: %v", err)
	}
	eff, _ = m2.EffectiveDevices("wireguard")
	if len(eff[0].PublicationIDs) != 0 {
		t.Fatalf("Unpublish did not strip pubA from device: %+v", eff[0].PublicationIDs)
	}
}

func TestManagerConcurrency(t *testing.T) {
	m := NewManager(nil)
	admin, _ := NewAdminProof("admin-1")
	_ = m.RegisterProvider(Capabilities{
		Provider:         "wireguard",
		SharesSingleApps: true,
		ManagesDevices:   true,
		BestIdentity:     KindDevice,
		Audiences:        []Audience{AudiencePrivate},
		Protocols:        []Protocol{ProtocolHTTP},
	})
	_ = m.ObserveRealm("wireguard", "wg:srv1")
	pub, _ := m.Publish(admin, "wireguard", "immich", "photos", ProtocolHTTP, 0, AudiencePrivate, false)

	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			num, err := m.AllocateDeviceNumber(admin, "wireguard")
			if err != nil {
				t.Errorf("AllocateDeviceNumber: %v", err)
				return
			}
			subj := fmt.Sprintf("wg-peer-%02d", n)
			if _, err := m.AddDevice(admin, "wireguard", subj, num, fmt.Sprintf("Dev %d", n)); err != nil {
				t.Errorf("AddDevice: %v", err)
				return
			}
			_ = m.SetDevicePublications(admin, "wireguard", subj, []string{pub.ID})
			_ = m.CheckPeerIdentity("wireguard", pub.ID, "wg:srv1", KindDevice, subj, "", "")
			_, _ = m.EffectiveDevices("wireguard")
			_, _ = m.SnapshotProvider("wireguard")
		}(i)
	}
	wg.Wait()
}
