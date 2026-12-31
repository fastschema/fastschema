package schema

import (
	"context"
	"fmt"
	"reflect"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/expr"
	"github.com/fastschema/fastschema/pkg/utils"
)

type Undefined struct{}

type GetterArgs struct {
	Schema *Schema
	Entity *entity.Entity
	Value  any
	Exist  bool
}

type SetterArgs struct {
	Schema *Schema
	Entity *entity.Entity
	Value  any
	Exist  bool
}

type SetterProgram = expr.Program[SetterArgs, any]
type GetterProgram = expr.Program[GetterArgs, any]

// ApplyGetters applies the getter programs to the given entity.
func (s *Schema) ApplyGetters(ctx context.Context, e *entity.Entity, configs ...expr.Config) error {
	for _, field := range s.Fields {
		if field.getterProgram == nil {
			continue
		}

		value, exist := e.Data().Get(field.Name)
		getter, err := field.getterProgram.Run(ctx, GetterArgs{
			Schema: s,
			Entity: e,
			Value:  value,
			Exist:  exist,
		}, configs...)
		if err != nil {
			return fmt.Errorf("failed to apply getter for field %s: %w", field.Name, err)
		}

		if getter.IsUndefined() {
			e.Delete(field.Name)
			continue
		}

		e.Set(field.Name, getter.Raw())
	}

	return nil
}

// ApplySetters applies the setter programs to the given entity.
func (s *Schema) ApplySetters(ctx context.Context, e *entity.Entity, configs ...expr.Config) error {
	for _, field := range s.Fields {
		if field.setterProgram == nil {
			continue
		}

		var setterValue any
		value, exist := e.Data().Get(field.Name)
		setter, err := field.setterProgram.Run(ctx, SetterArgs{
			Schema: s,
			Entity: e,
			Value:  value,
			Exist:  exist,
		}, configs...)

		if err != nil {
			return fmt.Errorf("failed to apply setter for field %s: %w", field.Name, err)
		}

		if setter.IsUndefined() {
			e.Delete(field.Name)
			continue
		}

		if field.Relation != nil {
			isM2M := field.Relation.Type == M2M
			isO2MOwner := field.Relation.Type == O2M && field.Relation.Owner

			idValue, err := utils.AnyToUint[uint64](setter.Raw())
			if err != nil {
				return fmt.Errorf("invalid setter value %v for field %s: %w", setter, field.Name, err)
			}

			if isM2M || isO2MOwner {
				setterValue = []*entity.Entity{entity.New(idValue)}
			} else {
				setterValue = entity.New(idValue)
			}
		} else {
			setterValue = setter.Raw()
		}

		e.Set(field.Name, setterValue)
	}

	return nil
}

// ApplyUpdateSetters is ApplySetters for the data of an update. The setters handle a
// value in the $set block like a plain one, and see both kinds together. A setter runs
// once, also for a field with a plain value and one in the block: the last one counts.
func (s *Schema) ApplyUpdateSetters(ctx context.Context, e *entity.Entity, configs ...expr.Config) error {
	set, ok := e.Get("$set").(*entity.Entity)
	if !ok || set == nil {
		return s.ApplySetters(ctx, e, configs...)
	}

	before, all := entity.New(), entity.NewWithIDField(e.GetIDField())
	for pair := e.First(); pair != nil; pair = pair.Next() {
		before.Set(pair.Key, pair.Value)
		if pair.Key == "$set" {
			for value := set.First(); value != nil; value = value.Next() {
				before.Set(value.Key, value.Value)
			}
		}
	}
	for pair := before.First(); pair != nil; pair = pair.Next() {
		all.Set(pair.Key, pair.Value)
	}

	if err := s.ApplySetters(ctx, all, configs...); err != nil {
		return err
	}

	for pair := before.First(); pair != nil; pair = pair.Next() {
		if _, exists := all.Data().Get(pair.Key); !exists {
			e.Delete(pair.Key)
			set.Delete(pair.Key)
		}
	}
	for pair := all.First(); pair != nil; pair = pair.Next() {
		old, existed := before.Data().Get(pair.Key)
		if existed && reflect.DeepEqual(old, pair.Value) {
			continue
		}

		_, inSet := set.Data().Get(pair.Key)
		if inSet {
			set.Set(pair.Key, pair.Value)
		}
		if _, isPlain := e.Data().Get(pair.Key); isPlain || !inSet {
			e.Set(pair.Key, pair.Value)
		}
	}

	return nil
}
