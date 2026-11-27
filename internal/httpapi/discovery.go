package httpapi

import (
	"fmt"
	"net/http"
	"sort"
	"sql-agent/internal/datasource"
	"sql-agent/internal/identity"
	"sql-agent/internal/sqlagent"
	"strings"
)

type discoverySource struct {
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	Database     string                 `json:"database"`
	TableCount   int                    `json:"table_count"`
	MatchedCount int                    `json:"matched_count"`
	Tables       []sqlagent.SchemaMatch `json:"tables"`
	Truncated    bool                   `json:"truncated"`
	score        int
}

type discoveryResponse struct {
	Status           string            `json:"status"`
	Overview         bool              `json:"overview"`
	Question         string            `json:"question"`
	Message          string            `json:"message"`
	Sources          []discoverySource `json:"sources"`
	Suggestions      []discoverySource `json:"suggestions"`
	AvailableSources int               `json:"available_sources"`
	MatchedSources   int               `json:"matched_sources"`
	MatchedTables    int               `json:"matched_tables"`
	Truncated        bool              `json:"truncated"`
	Warnings         []string          `json:"warnings,omitempty"`
}

func (a *API) discover(w http.ResponseWriter, r *http.Request, p identity.Principal) {
	actor, err := a.resolveIdentity(r)
	if err != nil {
		handleError(w, err, "")
		return
	}
	if !actor.AgentAccess {
		apiError(w, 403, "agent_forbidden", "此账号尚未获得数据发现使用权限。", "")
		return
	}
	var input struct {
		Question string `json:"question"`
	}
	if !decode(w, r, &input) {
		return
	}
	question := strings.TrimSpace(input.Question)
	if question == "" || len([]rune(question)) > 16000 {
		apiError(w, 400, "invalid_question", "请输入查询描述，长度不超过 16000 个字符。", "")
		return
	}
	writeJSON(w, http.StatusOK, a.discoverResult(r, p, question))
}

func (a *API) authorizedCatalogs(r *http.Request, p identity.Principal) ([]datasource.CatalogSource, []string) {
	catalogs := []datasource.CatalogSource{}
	warnings := []string{}
	if a.SourceCatalog != nil || a.CatalogFile != "" || a.Service != nil && a.Service.Engine != nil {
		if catalog, catalogErr := a.catalog(r.Context()); catalogErr == nil {
			catalog = catalog.ForRole(p.Role)
			if len(catalog.Tables) > 0 {
				name := a.DataSource
				if name == "" {
					name = "系统数据库"
				}
				catalogs = append(catalogs, datasource.CatalogSource{ID: "default", Name: name, Database: a.DatabaseName, Catalog: catalog})
			}
		} else {
			warnings = append(warnings, "系统数据库目录暂不可用；可继续查看其他可访问连接。")
		}
	}
	if a.Connections != nil {
		items, readErr := a.Connections.Catalogs(p)
		if readErr != nil {
			warnings = append(warnings, "部分连接目录暂不可用，请稍后重试。")
		} else {
			catalogs = append(catalogs, items...)
		}
	}
	return catalogs, warnings
}

func (a *API) discoverResult(r *http.Request, p identity.Principal, question string) discoveryResponse {
	catalogs, warnings := a.authorizedCatalogs(r, p)
	result := discoveryResponse{Status: "matched", Question: question, Sources: []discoverySource{}, Suggestions: []discoverySource{}, AvailableSources: len(catalogs), Warnings: warnings}
	overview := sqlagent.CatalogOverview(question)
	result.Overview = overview
	for _, source := range catalogs {
		matches := sqlagent.DiscoverSchema(question, source.Catalog, overview)
		sourceScore := sqlagent.MetadataScore(question, source.Name+" "+source.Database)
		if !overview && sourceScore > 0 && len(matches) == 0 {
			matches = sqlagent.DiscoverSchema(question, source.Catalog, true)
			for i := range matches {
				matches[i].Reason = "匹配数据库或连接名称"
			}
		}
		item := discoverySource{ID: source.ID, Name: source.Name, Database: source.Database, TableCount: len(source.Catalog.Tables), MatchedCount: len(matches), Tables: matches, score: sourceScore * 4}
		if len(matches) == 0 {
			item.Tables = sqlagent.DiscoverSchema("", source.Catalog, true)
			if len(item.Tables) > 3 {
				item.Tables = item.Tables[:3]
			}
			item.Truncated = len(item.Tables) < item.TableCount
			if len(result.Suggestions) < 5 {
				result.Suggestions = append(result.Suggestions, item)
			}
			continue
		}
		item.score += matches[0].Score
		result.MatchedTables += len(matches)
		if len(item.Tables) > 50 {
			item.Tables = item.Tables[:50]
			item.Truncated = true
		}
		result.Sources = append(result.Sources, item)
	}
	sort.SliceStable(result.Sources, func(i, j int) bool { return result.Sources[i].score > result.Sources[j].score })
	result.MatchedSources = len(result.Sources)
	if len(result.Sources) > 20 {
		result.Sources = result.Sources[:20]
		result.Truncated = true
	}
	if len(result.Sources) > 0 {
		result.Suggestions = []discoverySource{}
		result.Message = fmt.Sprintf("找到 %d 个可访问数据库连接中的 %d 张相关表或视图。查询业务数据时会自动定位相关来源。", result.MatchedSources, result.MatchedTables)
		if overview {
			result.Message = fmt.Sprintf("当前可访问 %d 个数据库连接，共 %d 张表或视图。以下展示已保存的授权目录。", result.MatchedSources, result.MatchedTables)
		}
	} else if len(catalogs) == 0 {
		result.Status, result.Message = "no_sources", "当前没有可访问的数据目录。请添加数据库连接，或联系管理员开通访问权限。"
	} else {
		result.Status, result.Message = "no_match", "未在当前可访问的表结构中找到匹配信息。以下是可用目录参考，不代表匹配结果；可更换关键词、切换数据库或更新连接的表结构。尚未查询业务记录，不能据此判断业务数据不存在。"
	}
	if len(result.Warnings) > 0 && result.Status != "matched" {
		result.Status, result.Message = "incomplete", "部分目录暂时无法读取，本次检索不完整。以下仅展示已读取的可用目录，请稍后重试。"
	}
	return result
}
