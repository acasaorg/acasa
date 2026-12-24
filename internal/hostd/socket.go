package hostd

import (
	"context"
	"fmt"
	"net"
	"os"
	"syscall"

	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/peer"
)

// SocketCredentials asks the kernel which user is on the other side of the Unix
// socket. The server must use it, or ResetAdmins refuses everybody.
func SocketCredentials() credentials.TransportCredentials {
	return socketCredentials{insecure.NewCredentials()}
}

type socketCredentials struct {
	credentials.TransportCredentials
}

type socketUser struct {
	credentials.CommonAuthInfo
	uid uint32
}

func (socketUser) AuthType() string { return "unix" }

func (socketCredentials) ServerHandshake(conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		return nil, nil, fmt.Errorf("%T is no Unix socket", conn)
	}
	raw, err := unix.SyscallConn()
	if err != nil {
		return nil, nil, err
	}
	var user *syscall.Ucred
	var userErr error
	err = raw.Control(func(fd uintptr) {
		user, userErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if err != nil {
		return nil, nil, err
	}
	if userErr != nil {
		return nil, nil, userErr
	}
	info := socketUser{uid: user.Uid}
	info.SecurityLevel = credentials.PrivacyAndIntegrity // it never leaves this computer
	return conn, info, nil
}

func (c socketCredentials) Clone() credentials.TransportCredentials {
	return socketCredentials{c.TransportCredentials.Clone()}
}

// callerIsUs reports whether the caller is the same user as this program: root
// on a real server, and the developer with --fake.
func callerIsUs(ctx context.Context) bool {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return false
	}
	user, ok := p.AuthInfo.(socketUser)
	return ok && int(user.uid) == os.Geteuid()
}
