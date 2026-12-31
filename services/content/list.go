package contentservice

import (
	"math"
	"strconv"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
)

// Pagination is a struct that contains pagination info and the data. Total and
// LastPage are 0 if the request asked not to count the records.
type Pagination struct {
	Total       uint             `json:"total"`
	PerPage     uint             `json:"per_page"`
	CurrentPage uint             `json:"current_page"`
	LastPage    uint             `json:"last_page"`
	Items       []*entity.Entity `json:"items"`
}

// NewPagination creates a new pagination struct.
func NewPagination(total, perPage, currentPage uint, items []*entity.Entity) *Pagination {
	// Without a limit, there is one page with all items.
	if perPage == 0 {
		return &Pagination{Total: total, CurrentPage: currentPage, LastPage: min(total, 1), Items: items}
	}

	return &Pagination{
		Total:       total,
		PerPage:     perPage,
		CurrentPage: currentPage,
		LastPage:    uint(math.Ceil(float64(total) / float64(perPage))),
		Items:       items,
	}
}

// pageAndLimit returns the requested page, which starts with 1, and its size. The
// limit 0 means that there is no limit.
func pageAndLimit(c fs.Context) (page, limit uint, err error) {
	pageArg, limitArg := max(c.ArgInt("page", 1), 1), c.ArgInt("limit", 10)
	if limitArg < 0 {
		return 0, 0, errors.BadRequest("limit must not be negative")
	}

	if limitArg > 0 && pageArg-1 > math.MaxInt/limitArg {
		return 0, 0, errors.BadRequest("page is too large")
	}

	return uint(pageArg), uint(limitArg), nil
}

// withCount returns whether the response needs the number of all matching records.
func withCount(c fs.Context) (bool, error) {
	count, err := strconv.ParseBool(c.Arg("count", "true"))
	if err != nil {
		return false, errors.BadRequest("count must be true or false")
	}

	return count, nil
}

func (cs *ContentService) List(c fs.Context, _ any) (*Pagination, error) {
	model, err := cs.model(c.Arg("schema"))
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

	// Records with the same value need an order as well: without it, pages can repeat
	// or miss records, and times are only stored in seconds.
	orders := []string{order}
	if name, desc := strings.CutPrefix(order, "-"); name != model.Schema().PrimaryKeyName() {
		prefix := ""
		if desc {
			prefix = "-"
		}
		orders = append(orders, prefix+model.Schema().PrimaryKeyName())
	}

	page, limit, err := pageAndLimit(c)
	if err != nil {
		return nil, err
	}

	count, err := withCount(c)
	if err != nil {
		return nil, err
	}

	total := 0
	if count {
		if total, err = model.Query(predicates...).Count(c, &db.QueryOption{}); err != nil {
			return nil, errors.BadRequest().Wrap(err)
		}
	}

	query := model.Query(predicates...).
		Select(columns...).
		Limit(limit).
		Offset((page - 1) * limit).
		Order(orders...)

	// Apply relation options if provided
	if relationOptions != nil {
		query = query.WithRelationOptions(relationOptions)
	}

	records, err := query.Get(c)
	if err != nil {
		return nil, queryError(err)
	}

	if err := cs.addFileLinks(model.Schema(), records...); err != nil {
		return nil, err
	}

	return NewPagination(uint(total), limit, page, records), nil
}
