// SPDX-License-Identifier: Apache-2.0

package remoteaccess

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	procReadBufSize  = 64 << 10
	maxProcLineBytes = 1 << 20
)

// ErrLoopbackPeerUnverified is returned when a loopback TCP connection cannot
// be uniquely matched to an ESTABLISHED socket owned by an allowed PID.
var ErrLoopbackPeerUnverified = errors.New("loopback peer process could not be verified")

// VerifyLoopbackPeerPID implements Danger 4 from docs/design/2026-12-24-more-remote-access-providers.md:
// before a remote-access provider reads from a loopback connection handed over
// by tsnet or Newt, it inspects /proc/net/tcp and /proc/net/tcp6 to find the
// single ESTABLISHED socket whose local address is callerAddr and whose remote
// address is listenerAddr, and verifies that socket inode is open in one of
// allowedPIDs (the plugin itself or its spawned Newt child — never trusting UID
// alone because a container may share the same UID).
//
// Operational invariants required of callers:
//   - Keep the accepted net.Conn open during verification and before reading any bytes.
//   - Pass only os.Getpid() and live, un-reaped child PIDs in allowedPIDs (to avoid PID reuse).
//   - Clients that half-close (FIN_WAIT) before verification fail closed.
//   - Zero matches or more than one match across tcp/tcp6 ALWAYS refuses the connection.
func VerifyLoopbackPeerPID(callerAddr, listenerAddr netip.AddrPort, allowedPIDs []int) error {
	tcp4, err4 := readProcFile("/proc/net/tcp")
	tcp6, err6 := readProcFile("/proc/net/tcp6")
	// Only tolerate os.ErrNotExist (e.g. IPv6 disabled); fail closed on any other read error.
	if err4 != nil && !errors.Is(err4, os.ErrNotExist) {
		return fmt.Errorf("%w: read /proc/net/tcp: %w", ErrLoopbackPeerUnverified, err4)
	}
	if err6 != nil && !errors.Is(err6, os.ErrNotExist) {
		return fmt.Errorf("%w: read /proc/net/tcp6: %w", ErrLoopbackPeerUnverified, err6)
	}
	if err4 != nil && err6 != nil {
		return fmt.Errorf("%w: neither /proc/net/tcp nor /proc/net/tcp6 is readable", ErrLoopbackPeerUnverified)
	}
	return verifyLoopbackPeerFromProc(tcp4, tcp6, readPIDSocketInodes, callerAddr, listenerAddr, allowedPIDs)
}

func readProcFile(p string) ([]byte, error) {
	f, err := os.Open(p) //nolint:gosec // fixed /proc/net/tcp{,6} paths only
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var buf bytes.Buffer
	buf.Grow(procReadBufSize)
	tmp := make([]byte, procReadBufSize)
	for {
		n, rerr := f.Read(tmp)
		if n > 0 {
			buf.Write(tmp[:n])
		}
		if errors.Is(rerr, io.EOF) {
			return buf.Bytes(), nil
		}
		if rerr != nil {
			return nil, rerr
		}
	}
}

func verifyLoopbackPeerFromProc(
	procTCP4, procTCP6 []byte,
	fdInodes func(pid int) ([]uint64, error),
	callerAddr, listenerAddr netip.AddrPort,
	allowedPIDs []int,
) error {
	if len(allowedPIDs) == 0 {
		return fmt.Errorf("%w: no allowed PIDs configured", ErrLoopbackPeerUnverified)
	}
	for _, pid := range allowedPIDs {
		if pid <= 0 {
			return fmt.Errorf("%w: invalid allowed PID %d", ErrLoopbackPeerUnverified, pid)
		}
	}
	if !callerAddr.IsValid() || !listenerAddr.IsValid() {
		return fmt.Errorf("%w: invalid address", ErrLoopbackPeerUnverified)
	}
	if callerAddr.Port() == 0 || listenerAddr.Port() == 0 {
		return fmt.Errorf("%w: zero port", ErrLoopbackPeerUnverified)
	}
	if callerAddr.Addr().Zone() != "" || listenerAddr.Addr().Zone() != "" {
		return fmt.Errorf("%w: zoned IPv6 address not permitted", ErrLoopbackPeerUnverified)
	}
	caller := netip.AddrPortFrom(callerAddr.Addr().Unmap(), callerAddr.Port())
	listener := netip.AddrPortFrom(listenerAddr.Addr().Unmap(), listenerAddr.Port())
	if !caller.Addr().IsLoopback() || !listener.Addr().IsLoopback() {
		return fmt.Errorf("%w: non-loopback address", ErrLoopbackPeerUnverified)
	}
	if caller.Addr().Is4() != listener.Addr().Is4() {
		return fmt.Errorf("%w: address family mismatch", ErrLoopbackPeerUnverified)
	}
	if caller == listener {
		return fmt.Errorf("%w: self-connected loopback endpoint refused", ErrLoopbackPeerUnverified)
	}

	var matchedInodes []uint64
	for _, raw := range [][]byte{procTCP4, procTCP6} {
		if len(raw) == 0 {
			continue
		}
		inodes, err := findMatchingProcInodes(raw, caller, listener)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrLoopbackPeerUnverified, err)
		}
		matchedInodes = append(matchedInodes, inodes...)
	}
	// Exact single match required: 0 or >1 lines refuses the connection.
	if len(matchedInodes) != 1 || matchedInodes[0] == 0 {
		return fmt.Errorf("%w: found %d matching ESTABLISHED loopback sockets", ErrLoopbackPeerUnverified, len(matchedInodes))
	}
	targetInode := matchedInodes[0]

	for _, pid := range allowedPIDs {
		inodes, err := fdInodes(pid)
		if err != nil {
			continue
		}
		if slices.Contains(inodes, targetInode) {
			return nil
		}
	}
	return fmt.Errorf("%w: socket inode %d not open in allowed PIDs", ErrLoopbackPeerUnverified, targetInode)
}

func findMatchingProcInodes(procData []byte, caller, listener netip.AddrPort) ([]uint64, error) {
	var out []uint64
	sc := bufio.NewScanner(bytes.NewReader(procData))
	sc.Buffer(make([]byte, 0, procReadBufSize), maxProcLineBytes)
	first := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if first {
			first = false
			if strings.HasPrefix(line, "sl") {
				continue
			}
		}
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		// /proc/net/tcp fields: sl local_address rem_address st tx:rx tr:tm retrnsmt uid timeout inode ...
		if len(fields) < 10 {
			continue
		}
		// State 01 == TCP_ESTABLISHED.
		if fields[3] != "01" {
			continue
		}
		localAP, ok1 := parseProcAddrPort(fields[1])
		remAP, ok2 := parseProcAddrPort(fields[2])
		if !ok1 || !ok2 {
			continue
		}
		if localAP == caller && remAP == listener {
			inode, err := strconv.ParseUint(fields[9], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("malformed inode %q on matching socket line", fields[9])
			}
			out = append(out, inode)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan proc table: %w", err)
	}
	return out, nil
}

func parseProcAddrPort(field string) (netip.AddrPort, bool) {
	hexIP, hexPort, ok := strings.Cut(field, ":")
	if !ok {
		return netip.AddrPort{}, false
	}
	portVal, err := strconv.ParseUint(hexPort, 16, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	raw, err := hex.DecodeString(hexIP)
	if err != nil {
		return netip.AddrPort{}, false
	}

	switch len(raw) {
	case 4:
		// Linux /proc/net/tcp prints IPv4 as one host-endian 32-bit hex word.
		v := binary.BigEndian.Uint32(raw)
		var ip [4]byte
		binary.NativeEndian.PutUint32(ip[:], v)
		return netip.AddrPortFrom(netip.AddrFrom4(ip), uint16(portVal)), true
	case 16:
		// Linux /proc/net/tcp6 prints 4 host-endian 32-bit hex words.
		var ip [16]byte
		for w := range 4 {
			v := binary.BigEndian.Uint32(raw[w*4 : w*4+4])
			binary.NativeEndian.PutUint32(ip[w*4:w*4+4], v)
		}
		return netip.AddrPortFrom(netip.AddrFrom16(ip).Unmap(), uint16(portVal)), true
	default:
		return netip.AddrPort{}, false
	}
}

func readPIDSocketInodes(pid int) ([]uint64, error) {
	fdDir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return nil, err
	}
	var inodes []uint64
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join(fdDir, e.Name()))
		if err != nil {
			continue
		}
		if strings.HasPrefix(target, "socket:[") && strings.HasSuffix(target, "]") {
			numStr := target[len("socket:[") : len(target)-1]
			if inode, err := strconv.ParseUint(numStr, 10, 64); err == nil {
				inodes = append(inodes, inode)
			}
		}
	}
	return inodes, nil
}
