module github.com/acasaorg/acasa/providers/netbird

go 1.27.5

require (
	github.com/acasaorg/acasa/providers/kit v0.0.0
	github.com/acasaorg/acasa/sdk v0.0.0
	github.com/netbirdio/netbird v0.86.0
)

replace (
	github.com/acasaorg/acasa/providers/kit => ../kit
	github.com/acasaorg/acasa/sdk => ../../sdk
	// From NetBird's own go.mod, which doesn't apply here by itself.
	github.com/cloudflare/circl => codeberg.org/cunicu/circl v0.0.0-20230801113412-fec58fc7b5f6
)
