package main

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/dotenv"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/shared/envname"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// copyVault is a named vault some variables are copied from.
type copyVault struct {
	Name     string               `json:"name"`
	Wraps    []env.NamedVaultWrap `json:"wraps"`
	KeyEpoch int                  `json:"key_epoch"`
	Envelope []byte               `json:"envelope"`
	Names    []string             `json:"names"`
}

// readDotenv says what the text of a .env file would set: names, and the lines it skips.
func readDotenv(r request) (any, error) {
	variables, skipped, err := dotenv.Parse(r.Text)
	if err != nil {
		return nil, err
	}
	return map[string]any{"names": variableNames(variables), "skipped": skipped}, nil
}

func variableNames(variables []dotenv.Variable) []string {
	names := make([]string, len(variables))
	for i, variable := range variables {
		names[i] = variable.Name
	}
	return names
}

// requestValues is what the request sets or removes. With `deleted` only the names count.
func (e *engine) requestValues(ctx context.Context, r request) ([]dotenv.Variable, error) {
	variables := append([]dotenv.Variable{}, r.Values...)
	if r.Text != "" {
		parsed, _, err := dotenv.Parse(r.Text)
		if err != nil {
			return nil, err
		}
		variables = append(variables, parsed...)
	}
	for _, record := range r.Copy {
		name, value, err := e.openRecord(ctx, record)
		if err != nil {
			return nil, err
		}
		variables = append(variables, dotenv.Variable{Name: name, Value: string(value)})
		clear(value)
	}
	if from := r.CopyVault; from != nil {
		key, err := env.OpenNamedVaultKey(&e.keys, e.head.AccountID, from.Name, from.Wraps)
		if err != nil {
			return nil, err
		}
		defer clear(key)
		values, err := recipe.OpenValues(key, from.Name, from.KeyEpoch, from.Envelope)
		if err != nil {
			return nil, err
		}
		for _, name := range from.Names {
			value, ok := values[name]
			if !ok {
				return nil, errors.New(name + " is no longer in " + from.Name + ".")
			}
			variables = append(variables, dotenv.Variable{Name: name, Value: value})
		}
	}
	if len(variables) == 0 {
		return nil, errors.New("There are no variables to save.")
	}
	seen := map[string]bool{}
	for _, variable := range variables {
		if seen[variable.Name] {
			return nil, env.ErrInvalid
		}
		seen[variable.Name] = true
		if r.Deleted {
			continue // a name that is already there can always be removed
		}
		if err := envname.Check(variable.Name); err != nil {
			return nil, err
		}
	}
	return variables, nil
}
