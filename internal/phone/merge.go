package phone

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/chrismoussounda/mbongo/internal/bank"
)

// Merge shows a phone the prompts of several services that reach the same operator's wallets,
// such as an operator's own API and an aggregator collecting through it.
func Merge(ops ...Operator) Operator { return merged(ops) }

type merged []Operator

func (m merged) Prompts(ctx context.Context, phone string) ([]bank.Prompt, error) {
	return m.collect(func(op Operator) ([]bank.Prompt, error) { return op.Prompts(ctx, phone) })
}

func (m merged) Waiting(ctx context.Context) ([]bank.Prompt, error) {
	return m.collect(func(op Operator) ([]bank.Prompt, error) { return op.Waiting(ctx) })
}

// collect keeps the oldest prompt first, as each service lists its own.
func (m merged) collect(f func(Operator) ([]bank.Prompt, error)) ([]bank.Prompt, error) {
	var all []bank.Prompt
	for _, op := range m {
		list, err := f(op)
		if err != nil {
			return nil, err
		}
		all = append(all, list...)
	}
	slices.SortStableFunc(all, func(a, b bank.Prompt) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return all, nil
}

// Answer goes to the service that owns the transaction.
func (m merged) Answer(ctx context.Context, transactionID string, approve bool) error {
	for _, op := range m {
		if err := op.Answer(ctx, transactionID, approve); !errors.Is(err, bank.ErrNotFound) {
			return err
		}
	}
	return bank.ErrNotFound
}

func (m merged) Describe(ctx context.Context, t bank.Transaction) (string, string, error) {
	for _, op := range m {
		if who, ref, err := op.Describe(ctx, t); !errors.Is(err, bank.ErrNotFound) {
			return who, ref, err
		}
	}
	return "", "", bank.ErrNotFound
}
