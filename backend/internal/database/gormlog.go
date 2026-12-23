package database

import (
	"context"
	"fmt"
	"log"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/utils"
)

// gormLogger is GORM's logger without row values. GORM's default logger
// prints a failed (or slow) statement with its bound values filled in and
// the driver error's text, which put webhook URLs and their tokens in the
// log. This one prints the SQL with its placeholders (ParamsFilter drops the
// values) and the error as ErrorSummary.
type gormLogger struct {
	level logger.LogLevel
	slow  time.Duration
}

var _ gorm.ParamsFilter = (*gormLogger)(nil)

// NewGormLogger logs failed statements only, like logger.Default at
// logger.Error, without their values.
func NewGormLogger() logger.Interface {
	return &gormLogger{level: logger.Error, slow: 200 * time.Millisecond}
}

func (l *gormLogger) LogMode(level logger.LogLevel) logger.Interface {
	c := *l
	c.level = level
	return &c
}

func (l *gormLogger) Info(_ context.Context, msg string, data ...interface{}) {
	if l.level >= logger.Info {
		log.Printf("%s [info] "+msg, append([]interface{}{utils.FileWithLineNum()}, data...)...)
	}
}

func (l *gormLogger) Warn(_ context.Context, msg string, data ...interface{}) {
	if l.level >= logger.Warn {
		log.Printf("%s [warn] "+msg, append([]interface{}{utils.FileWithLineNum()}, data...)...)
	}
}

func (l *gormLogger) Error(_ context.Context, msg string, data ...interface{}) {
	if l.level >= logger.Error {
		log.Printf("%s [error] "+msg, append([]interface{}{utils.FileWithLineNum()}, data...)...)
	}
}

// Trace logs a statement. It calls utils.FileWithLineNum itself (not
// through another logger), so the line shown is the caller's, past GORM.
func (l *gormLogger) Trace(_ context.Context, begin time.Time, fc func() (string, int64), err error) {
	if l.level <= logger.Silent {
		return
	}
	elapsed := time.Since(begin)
	var what string
	switch {
	case err != nil && l.level >= logger.Error:
		what = ErrorSummary(err)
	case elapsed > l.slow && l.slow != 0 && l.level >= logger.Warn:
		what = fmt.Sprintf("SLOW SQL >= %v", l.slow)
	case l.level == logger.Info:
		what = "sql"
	default:
		return
	}
	sql, rows := fc()
	rowCount := "-"
	if rows != -1 {
		rowCount = fmt.Sprint(rows)
	}
	log.Printf("%s %s [%.3fms] [rows:%s] %s", utils.FileWithLineNum(), what, float64(elapsed.Nanoseconds())/1e6, rowCount, sql)
}

// ParamsFilter drops the bound values, so the SQL GORM hands to Trace keeps
// its placeholders.
func (l *gormLogger) ParamsFilter(_ context.Context, sql string, _ ...interface{}) (string, []interface{}) {
	return sql, nil
}
