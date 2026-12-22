package udpflow

import "crypto/sha256"

// IDOf is the channel ID both ends derive from the request that opened the channel.
func IDOf(request string) ID {
	sum := sha256.Sum256([]byte(request))
	return ID(sum[:channelSize])
}
