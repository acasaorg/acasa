// SPDX-License-Identifier: Apache-2.0

package remoteaccess

import (
	"errors"
	"net/netip"
	"testing"
)

func TestVerifyLoopbackPeerFromProc(t *testing.T) {
	t.Parallel()

	// 127.0.0.1 in little-endian hex is 0100007F.
	// Port 45000 = 0xAFC8, Port 18080 = 0x46A0.
	procTCP4 := []byte(`  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:AFC8 0100007F:46A0 01 00000000:00000000 00:00000000 00000000  1000        0 98765 1 00000000 20 4 0 10 -1
   1: 0100007F:46A0 0100007F:AFC8 01 00000000:00000000 00:00000000 00000000  1000        0 11111 1 00000000 20 4 0 10 -1
`)

	caller := netip.MustParseAddrPort("127.0.0.1:45000")
	listener := netip.MustParseAddrPort("127.0.0.1:18080")

	inodesByPID := func(pid int) ([]uint64, error) {
		if pid == 4242 {
			return []uint64{98765}, nil
		}
		if pid == 9999 {
			return []uint64{11111}, nil // our own listener end proves nothing!
		}
		return nil, nil
	}

	// Exact single match owned by allowed PID succeeds (even via IPv4-mapped IPv6).
	if err := verifyLoopbackPeerFromProc(procTCP4, nil, inodesByPID, netip.MustParseAddrPort("[::ffff:127.0.0.1]:45000"), listener, []int{4242}); err != nil {
		t.Fatalf("valid loopback peer failed: %v", err)
	}

	// Ownership of listener's own socket (11111) MUST NOT satisfy caller check (98765).
	if err := verifyLoopbackPeerFromProc(procTCP4, nil, inodesByPID, caller, listener, []int{9999}); !errors.Is(err, ErrLoopbackPeerUnverified) {
		t.Fatalf("wrong PID err = %v, want ErrLoopbackPeerUnverified", err)
	}

	// Duplicate matching lines (within tcp4 OR across tcp4+tcp6) MUST refuse!
	dupTCP4 := append(append([]byte(nil), procTCP4...), []byte("   2: 0100007F:AFC8 0100007F:46A0 01 00000000:00000000 00:00000000 00000000  1000        0 98765 1 00000000 20 4 0 10 -1\n")...)
	if err := verifyLoopbackPeerFromProc(dupTCP4, nil, inodesByPID, caller, listener, []int{4242}); !errors.Is(err, ErrLoopbackPeerUnverified) {
		t.Fatalf("duplicate line err = %v, want ErrLoopbackPeerUnverified", err)
	}
	// IPv4-mapped IPv6 in tcp6 (::ffff:127.0.0.1 = 0000000000000000FFFF00000100007F in LE 32-bit words).
	mappedTCP6 := []byte(`  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0000000000000000FFFF00000100007F:AFC8 0000000000000000FFFF00000100007F:46A0 01 00000000:00000000 00:00000000 00000000  1000        0 98765 1 00000000
`)
	if err := verifyLoopbackPeerFromProc(nil, mappedTCP6, inodesByPID, caller, listener, []int{4242}); err != nil {
		t.Fatalf("IPv4-mapped IPv6 in procTCP6 failed: %v", err)
	}
	if err := verifyLoopbackPeerFromProc(procTCP4, mappedTCP6, inodesByPID, caller, listener, []int{4242}); !errors.Is(err, ErrLoopbackPeerUnverified) {
		t.Fatalf("cross-table duplicate err = %v, want ErrLoopbackPeerUnverified", err)
	}

	// Self-connect (caller == listener), invalid/empty PIDs, non-ESTABLISHED state, malformed inode, non-loopback MUST refuse!
	if err := verifyLoopbackPeerFromProc(procTCP4, nil, inodesByPID, listener, listener, []int{4242}); !errors.Is(err, ErrLoopbackPeerUnverified) {
		t.Fatalf("self-connect err = %v, want ErrLoopbackPeerUnverified", err)
	}
	if err := verifyLoopbackPeerFromProc(procTCP4, nil, inodesByPID, caller, listener, []int{4242, 0}); !errors.Is(err, ErrLoopbackPeerUnverified) {
		t.Fatalf("zero PID in allowedPIDs err = %v, want ErrLoopbackPeerUnverified", err)
	}
	nonEst := []byte(`  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:AFC8 0100007F:46A0 04 00000000:00000000 00:00000000 00000000  1000        0 98765 1 00000000
`)
	if err := verifyLoopbackPeerFromProc(nonEst, nil, inodesByPID, caller, listener, []int{4242}); !errors.Is(err, ErrLoopbackPeerUnverified) {
		t.Fatalf("FIN_WAIT state err = %v, want ErrLoopbackPeerUnverified", err)
	}
	badInode := []byte(`  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:AFC8 0100007F:46A0 01 00000000:00000000 00:00000000 00000000  1000        0 notanumber 1 00000000
`)
	if err := verifyLoopbackPeerFromProc(badInode, nil, inodesByPID, caller, listener, []int{4242}); !errors.Is(err, ErrLoopbackPeerUnverified) {
		t.Fatalf("malformed inode err = %v, want ErrLoopbackPeerUnverified", err)
	}
	if err := verifyLoopbackPeerFromProc(procTCP4, nil, inodesByPID, netip.MustParseAddrPort("10.0.0.2:45000"), listener, []int{4242}); !errors.Is(err, ErrLoopbackPeerUnverified) {
		t.Fatalf("non-loopback err = %v, want ErrLoopbackPeerUnverified", err)
	}

	// IPv6 loopback (::1 = 00000000000000000000000001000000 in 4 LE 32-bit words).
	procTCP6 := []byte(`  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000001000000:AFC8 00000000000000000000000001000000:46A0 01 00000000:00000000 00:00000000 00000000  1000        0 98765 1 00000000
`)
	if err := verifyLoopbackPeerFromProc(nil, procTCP6, inodesByPID, netip.MustParseAddrPort("[::1]:45000"), netip.MustParseAddrPort("[::1]:18080"), []int{4242}); err != nil {
		t.Fatalf("valid IPv6 loopback peer failed: %v", err)
	}
}
