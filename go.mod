module github.com/acasaorg/acasa

go 1.27.5

ignore (
	./web/client-generator/node_modules
	./web/node_modules
)

require (
	github.com/danielgtaylor/huma/v2 v2.41.0
	golang.org/x/crypto v0.62.0
	golang.org/x/text v0.45.0
	google.golang.org/grpc v1.86.0
)

require (
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260921155816-b14227669459 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)
