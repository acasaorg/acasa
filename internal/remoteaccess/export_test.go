package remoteaccess

import "time"

// Hurry is for tests that don't want to wait.
func Hurry(k *Keeper) { k.look, k.again = 50*time.Millisecond, 100*time.Millisecond }
