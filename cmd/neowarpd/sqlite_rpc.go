package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Rycen7822/NeoWarp/core/sqliteinspect"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func (d *Daemon) registerSQLiteMethods() {
	d.server.Register(rpcv1.MethodSQLiteInspect, d.handleSQLiteInspect)
	d.server.Register(rpcv1.MethodSQLiteQueryRO, d.handleSQLiteQueryRO)
}

func (d *Daemon) handleSQLiteInspect(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.SQLiteInspectParams](raw)
	if err != nil {
		return nil, err
	}
	snap, err := sqliteinspect.Inspect(ctx, params.Path, params.Table, params.Limit)
	if err != nil {
		return nil, mapSQLiteInspectError(err)
	}
	res := rpcv1.SQLiteInspectResult{
		Path:        snap.Path,
		Tables:      snap.Tables,
		ActiveTable: snap.ActiveTable,
	}
	if len(snap.Schema) > 0 {
		res.Schema = make([]rpcv1.SQLiteColumn, len(snap.Schema))
		for i, col := range snap.Schema {
			res.Schema[i] = rpcv1.SQLiteColumn{
				Name:       col.Name,
				Type:       col.Type,
				NotNull:    col.NotNull,
				PrimaryKey: col.PrimaryKey,
			}
		}
	}
	if snap.Data != nil {
		res.Data = &rpcv1.SQLiteTableData{
			Headers:   snap.Data.Headers,
			Rows:      snap.Data.Rows,
			TotalRows: snap.Data.TotalRows,
			Truncated: snap.Data.Truncated,
		}
	}
	return res, nil
}

func (d *Daemon) handleSQLiteQueryRO(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.SQLiteQueryROParams](raw)
	if err != nil {
		return nil, err
	}
	out, err := sqliteinspect.QueryRO(ctx, params.Path, params.Query, params.MaxRows, params.TimeoutMS)
	if err != nil {
		return nil, mapSQLiteInspectError(err)
	}
	return rpcv1.SQLiteQueryROResult{
		Path:      out.Path,
		Columns:   out.Columns,
		Rows:      out.Rows,
		RowCount:  out.RowCount,
		Truncated: out.Truncated,
		Latest:    out.Latest,
	}, nil
}

func mapSQLiteInspectError(err error) error {
	if errors.Is(err, sqliteinspect.ErrInvalidPath) ||
		errors.Is(err, sqliteinspect.ErrTableNotFound) ||
		errors.Is(err, sqliteinspect.ErrReadOnlySQLViolation) ||
		errors.Is(err, sqliteinspect.ErrWSLUNCRejected) {
		return invalidParamsErr(err)
	}
	return err
}
