package api

import (
	"context"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

func (c *Client) ClientConfiguration(ctx context.Context) (clientapi.ClientConfiguration, error) {
	return clientapi.FetchClientConfiguration(ctx, c.do)
}

// CheckPrivateName needs no credential: the machine guard has none.
func (c *Client) CheckPrivateName(ctx context.Context, name string) (clientapi.PrivateName, error) {
	return clientapi.CheckPrivateName(ctx, c.do, name)
}
