package chat

import (
	"context"

	"waddleby.local/waddleby/turn"
)

// textGateway answers without anything to show.
func textGateway(read func(context.Context, turn.Scope, turn.ToolQuery) (string, error)) turn.Gateway {
	return func(ctx context.Context, scope turn.Scope, q turn.ToolQuery) (turn.ToolResult, error) {
		text, err := read(ctx, scope, q)
		return turn.ToolResult{Text: text}, err
	}
}
