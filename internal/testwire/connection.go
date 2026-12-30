package testwire

import (
	"context"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
)

// Connect opens a client with the same routing and login as a CLI command.
func Connect(opts connect.Options, term cliout.Console) (*chunkclient.Client, error) {
	client, _, err := ConnectAgain(opts, term)
	return client, err
}

// ConnectAgain returns a second dial bound to the same endpoint and login.
func ConnectAgain(opts connect.Options, term cliout.Console) (*chunkclient.Client, func() (*chunkclient.Client, error), error) {
	target, err := connect.NewTarget(opts)
	if err != nil {
		return nil, nil, err
	}
	login, err := connect.Login(opts, target.FirstEndpoint(), term)
	if err != nil {
		return nil, nil, err
	}
	client, endpoint, err := target.OpenCommand(login, 0)
	return client, func() (*chunkclient.Client, error) {
		return connect.Dial(context.Background(), opts, endpoint.URI, login)
	}, err
}
