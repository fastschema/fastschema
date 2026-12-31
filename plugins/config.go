package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
	"github.com/fastschema/qjs"
	"github.com/mitchellh/mapstructure"
)

type AppConfig struct {
	config *fs.Config
	plugin *Plugin
	app    AppLike

	jobError error // of all calls of AddJob
	closed   bool  // after Config
}

func NewAppConfig(plugin *Plugin, app AppLike, set map[string]any) *AppConfig {
	return &AppConfig{
		config: app.Config(),
		plugin: plugin,
		app:    app,
	}
}

// protectedConfigs limit what plugins can do, so plugins can not change them. The commands
// for the schemas use their configuration without the plugins.
var protectedConfigs = []string{"plugin_config", "outbound_config", "schema_config", "backup_config"}

// fileConfigs name the directories and files that the app uses. Plugins with restricted
// files can not change them. The decoder uses "-" for the fields without a name in JSON,
// such as the database and the logger.
var fileConfigs = []string{"dir", "storage_config", "db_config", "logger_config", "-"}

func (ac *AppConfig) Set(config map[string]any) error {
	protectedKeys := protectedConfigs
	if ac.plugin.access.restrictFiles {
		protectedKeys = slices.Concat(protectedConfigs, fileConfigs)
	}

	for key := range config {
		for _, protected := range protectedKeys {
			// The decoder ignores the case.
			if strings.EqualFold(key, protected) {
				return fmt.Errorf("%s can not be changed by a plugin", protected)
			}
		}
	}

	decoder, _ := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		TagName: "json",
		Result:  ac.config,
	})

	if err := decoder.Decode(config); err != nil {
		return err
	}

	return nil
}

func (ac *AppConfig) AddSchemas(schemas ...*schema.Schema) error {
	if ac.plugin.access.restrictFiles {
		for _, s := range schemas {
			if err := checkSchemaNames(s); err != nil {
				return err
			}
		}
	}

	for _, s := range schemas {
		// Mark both schema and all its fields as system
		s.MarkAsSystem()
		ac.config.SystemSchemas = append(ac.config.SystemSchemas, s)
	}

	return nil
}

// checkSchemaNames returns an error for names that could be a path. The app can save a
// schema in a file with its name, and the names of the fields are a part of the names of
// junction tables.
func checkSchemaNames(s *schema.Schema) error {
	if s == nil {
		return errors.New("the schema is missing")
	}

	names := []string{s.Name}
	for _, field := range s.Fields {
		if field == nil {
			continue
		}
		names = append(names, field.Name)
		if relation := field.Relation; relation != nil {
			names = append(names, relation.TargetSchemaName, relation.TargetFieldName, relation.JunctionTable,
				relation.SourceColumn, relation.TargetColumn)
		}
	}
	for _, name := range names {
		if strings.ContainsAny(name, `/\`) {
			return fmt.Errorf(`schema %q: the name %q can not have the characters / and \`, s.Name, name)
		}
	}

	return nil
}

func (ac *AppConfig) OnPreDBQuery(value *qjs.Value) (err error) {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPreDBQuery(func(c context.Context, option *db.QueryOption) (err error) {
			_, err = ac.plugin.InvokeJsFunc(jsFuncName, c, option)
			return
		})
	})
}

func (ac *AppConfig) OnPostDBQuery(value *qjs.Value) error {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPostDBQuery(func(
			c context.Context,
			option *db.QueryOption,
			entities []*entity.Entity,
		) (_ []*entity.Entity, err error) {
			_, err = ac.plugin.InvokeJsFunc(jsFuncName, c, option, entities)
			return entities, err
		})
	})
}

func (ac *AppConfig) OnPreDBExec(value *qjs.Value) error {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPreDBExec(func(
			c context.Context,
			option *db.QueryOption,
		) (err error) {
			_, err = ac.plugin.InvokeJsFunc(jsFuncName, c, option)
			return err
		})
	})
}

func (ac *AppConfig) OnPostDBExec(value *qjs.Value) error {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPostDBExec(func(
			c context.Context,
			option *db.QueryOption,
			result sql.Result,
		) (err error) {
			_, err = ac.plugin.InvokeJsFunc(jsFuncName, c, option, result)
			return err
		})
	})
}

func (ac *AppConfig) OnPreDBCreate(value *qjs.Value) error {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPreDBCreate(func(
			c context.Context,
			schema *schema.Schema,
			createData *entity.Entity,
		) (err error) {
			_, err = ac.plugin.InvokeJsFunc(jsFuncName, c, schema, createData)
			return err
		})
	})
}

func (ac *AppConfig) OnPostDBCreate(value *qjs.Value) error {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPostDBCreate(func(
			c context.Context,
			schema *schema.Schema,
			createData *entity.Entity,
			createdID any,
		) (err error) {
			_, err = ac.plugin.InvokeJsFunc(
				jsFuncName,
				c,
				schema,
				createData,
				createdID,
			)
			return err
		})
	})
}

func (ac *AppConfig) OnPreDBUpdate(value *qjs.Value) error {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPreDBUpdate(func(
			c context.Context,
			schema *schema.Schema,
			predicates *[]*db.Predicate,
			updateData *entity.Entity,
		) (err error) {
			_, err = ac.plugin.InvokeJsFunc(
				jsFuncName,
				c,
				schema,
				predicates,
				updateData,
			)
			return err
		})
	})
}

func (ac *AppConfig) OnPostDBUpdate(value *qjs.Value) error {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPostDBUpdate(func(
			c context.Context,
			schema *schema.Schema,
			predicates *[]*db.Predicate,
			updateData *entity.Entity,
			originalEntities []*entity.Entity,
			affected int,
		) (err error) {
			_, err = ac.plugin.InvokeJsFunc(
				jsFuncName,
				c,
				schema,
				predicates,
				updateData,
				originalEntities,
				affected,
			)
			return err
		})
	})
}

func (ac *AppConfig) OnPreDBDelete(value *qjs.Value) error {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPreDBDelete(func(
			c context.Context,
			schema *schema.Schema,
			predicates *[]*db.Predicate,
		) (err error) {
			_, err = ac.plugin.InvokeJsFunc(jsFuncName, c, schema, predicates)
			return err
		})
	})
}

func (ac *AppConfig) OnPostDBDelete(value *qjs.Value) error {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPostDBDelete(func(
			c context.Context,
			schema *schema.Schema,
			predicates *[]*db.Predicate,
			originalEntities []*entity.Entity,
			affected int,
		) (err error) {
			_, err = ac.plugin.InvokeJsFunc(
				jsFuncName,
				c,
				schema,
				predicates,
				originalEntities,
				affected,
			)
			return err
		})
	})
}

func (ac *AppConfig) OnPreResolve(value *qjs.Value) (err error) {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPreResolve(func(c fs.Context) error {
			_, err := ac.plugin.InvokeJsFunc(jsFuncName, c)
			return err
		})
	})
}

func (ac *AppConfig) OnPostResolve(value *qjs.Value) (err error) {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPostResolve(func(c fs.Context) error {
			_, err := ac.plugin.InvokeJsFunc(jsFuncName, c)
			return err
		})
	})
}

func (ac *AppConfig) OnPreUserRegister(value *qjs.Value) error {
	return ac.plugin.WithJSFuncName(value, func(jsFuncName string) {
		ac.app.OnPreUserRegister(func(
			ctx context.Context,
			in *fs.RegistrationInput,
		) (err error) {
			_, err = ac.plugin.InvokeJsFunc(jsFuncName, ctx, in)
			return err
		})
	})
}
