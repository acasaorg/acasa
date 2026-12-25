module github.com/acasaorg/acasa/providers/wireguard

go 1.27.5

require (
	github.com/acasaorg/acasa/sdk v0.0.0
	golang.zx2c4.com/wireguard v0.0.0-20261024220952-b3bc704ef0ee
	google.golang.org/grpc v1.86.0
	gvisor.dev/gvisor v0.0.0-20250503011706-39ed1f5ac29c
)

require (
	github.com/google/btree v1.1.3 // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	golang.zx2c4.com/wintun v0.0.0-20230126152724-0fa3db229ce2 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260921155816-b14227669459 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/acasaorg/acasa/sdk => ../../sdk
