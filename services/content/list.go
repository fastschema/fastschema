package contentservice

import (
	"math"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
)

// Pagination is a struct that contains pagination info and the data.
type Pagination struct {
	Total       uint             `json:"total"`
	PerPage     uint             `json:"per_page"`
	CurrentPage uint             `json:"current_page"`
	LastPage    uint             `json:"last_page"`
	Items       []*entity.Entity `json:"items"`
}

// NewPagination creates a new pagination struct.
func NewPagination(total, perPage, currentPage uint, items []*entity.Entity) *Pagination {
	return &Pagination{
		Total:       total,
		PerPage:     perPage,
		CurrentPage: currentPage,
		LastPage:    uint(math.Ceil(float64(total) / float64(perPage))),
		Items:       items,
	}
}

func (cs *ContentService) List(c fs.Context, _ any) (*Pagination, error) {
	model, err := cs.DB().Model(c.Arg("schema"))
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}
	if err := cs.checkRead(c, model.Schema()); err != nil {
		return nil, err
	}

	predicates, err := db.CreatePredicatesFromFilterObject(
		cs.DB().SchemaBuilder(),
		model.Schema(),
		c.Arg("filter", ""),
	)
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}

	relationOptions, err := db.ParseRelationOptions(c.Arg("select_options", ""))
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}

	columns := []string{}
	access := relationaccess.New(c, cs.DB().SchemaBuilder())
	if fields := c.Arg("select", ""); fields != "" {
		columns = strings.Split(fields, ",")
	} else if model.Schema().Name == "user" && access.CanRead("role") {
		columns = []string{"roles"}
	}
	if err := checkRelations(access, model.Schema(), columns, relationOptions, predicates); err != nil {
		return nil, err
	}

	order := c.Arg("sort", "-"+model.Schema().PrimaryKeyName())
	if err := access.Order(model.Schema(), order); err != nil {
		return nil, err
	}

	total, err := model.Query(predicates...).Count(c, &db.QueryOption{})
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}

	page := uint(c.ArgInt("page", 1))
	limit := uint(c.ArgInt("limit", 10))
	query := model.Query(predicates...).
		Select(columns...).
		Limit(limit).
		Offset((page - 1) * limit).
		Order(order)

	// Apply relation options if provided
	if relationOptions != nil {
		query = query.WithRelationOptions(relationOptions)
	}

	records, err := query.Get(c)
	if err != nil {
		return nil, errors.InternalServerError(err.Error())
	}

	return NewPagination(uint(total), limit, page, records), nil
}
