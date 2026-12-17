package source

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DataWave 交易所（https://datawave.sh/console/exchange）是 DataWave 用户之间的二手挂单市场：
// 用户把自己名下的云主机挂出来卖，页面本身是 console 的一部分，接口在 prod-api 下，
// 需要登录令牌（cookie 里的 DataWave_token，RuoYi 的 JWT）。
// 这里只读列表，不做任何交易操作。

var ErrDataWaveAuth = errors.New("DataWave 登录令牌已失效或无权限")

const DataWaveBase = "https://datawave.sh"

// dataWavePageSize 为单页条数；当前在售挂单只有十几条，一次请求即可取完。
const dataWavePageSize = 100

// dataWaveTimeout 限制单次列表请求的耗时，避免卡住整轮轮询。
const dataWaveTimeout = 20 * time.Second

// DataWaveListing 为一条在售挂单。金额单位是人民币，RenewPriceOneMonth 为原套餐的月付续费价。
type DataWaveListing struct {
	ID           int64   `json:"id"`
	Price        float64 `json:"price"`
	Status       string  `json:"status"`
	InstanceName string  `json:"instanceName"`
	ClusterName  string  `json:"clusterName"`
	FirstName    string  `json:"firstName"`
	SecondName   string  `json:"secondName"`
	OSName       string  `json:"osName"`
	CPU          float64 `json:"cpu"`
	Memory       float64 `json:"memory"`
	Disk         float64 `json:"disk"`
	Bandwidth    float64 `json:"bandwidth"`
	Flows        float64 `json:"flows"`
	UsedFlows    float64 `json:"usedFlows"`
	RenewPrice   string  `json:"renewPriceOneMonth"`
	ExpireTime   string  `json:"expireTime"`
	UserName     string  `json:"userName"`
	CreateTime   string  `json:"createTime"`
	Remark       string  `json:"remark"`
}

type DataWave struct {
	Base   string
	Client *http.Client
}

func NewDataWave(c *http.Client) *DataWave {
	return &DataWave{Base: DataWaveBase, Client: c}
}

// dataWaveMaxPages 是单轮最多翻的页数，只防接口异常导致死循环：100 页 × 100 条，远超实际挂单量。
const dataWaveMaxPages = 100

// Listings 返回全部在售挂单（status=0）。令牌失效时返回可直接展示给用户的错误。
//
// 调用方会把“这次没出现的挂单”判为已售出，所以必须拿全：翻页途中失败、或翻完数量与
// total 对不上（翻页期间挂单增减导致错位），都返回错误，宁可这轮不更新，也不能误报售罄。
func (d *DataWave) Listings(ctx context.Context, token string) ([]DataWaveListing, error) {
	base := d.Base
	if base == "" {
		base = DataWaveBase
	}
	var out []DataWaveListing
	seen := map[int64]bool{}
	total := 0
	for page := 1; ; page++ {
		if page > dataWaveMaxPages {
			return nil, fmt.Errorf("DataWave 交易所挂单超过 %d 页，已停止翻页", dataWaveMaxPages)
		}
		items, t, err := d.page(ctx, base, token, page)
		if err != nil {
			return nil, err
		}
		total = t
		for _, it := range items {
			if !seen[it.ID] { // 翻页期间有新挂单时同一条可能出现在两页，按 ID 去重
				seen[it.ID] = true
				out = append(out, it)
			}
		}
		if len(items) < dataWavePageSize || page*dataWavePageSize >= total {
			break
		}
	}
	if len(out) != total {
		return nil, fmt.Errorf("DataWave 交易所挂单没取全（%d/%d），翻页期间列表有变化，下一轮重试", len(out), total)
	}
	return out, nil
}

func (d *DataWave) page(ctx context.Context, base, token string, page int) ([]DataWaveListing, int, error) {
	q := url.Values{}
	q.Set("pageNum", strconv.Itoa(page))
	q.Set("pageSize", strconv.Itoa(dataWavePageSize))
	q.Set("status", "0") // 0 = 在售
	cctx, cancel := context.WithTimeout(ctx, dataWaveTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, base+"/prod-api/serverExchange/list?"+q.Encode(), nil)
	if err != nil {
		return nil, 0, err
	}
	// 接口既要 Authorization 也要同名 cookie，缺一个都是 401。
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Cookie", "DataWave_token="+token)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Referer", base+"/console/exchange")
	req.Header.Set("User-Agent", UserAgent)
	resp, err := d.Client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("DataWave 交易所请求失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, 0, fmt.Errorf("DataWave 交易所响应读取失败: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		// 403 也可能是 Cloudflare 拦截页：只有返回 JSON 里的鉴权提示才归因到令牌，
		// 否则提示网络侧拦截，避免用户反复换令牌却无效。
		if bytes.Contains(body, []byte("认证失败")) || resp.StatusCode == http.StatusUnauthorized {
			return nil, 0, fmt.Errorf("%w（HTTP %d），请在「DataWave 交易所」页重新填写", ErrDataWaveAuth, resp.StatusCode)
		}
		return nil, 0, fmt.Errorf("DataWave 交易所请求被拦截（HTTP %d），可能是 Cloudflare 或出口 IP 问题", resp.StatusCode)
	default:
		return nil, 0, fmt.Errorf("DataWave 交易所请求失败: HTTP %d", resp.StatusCode)
	}
	var r struct {
		Code  json.Number       `json:"code"`
		Total *int              `json:"total"`
		Rows  []DataWaveListing `json:"rows"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		// 非 JSON（例如 Cloudflare 的拦截页）时给出可判断的提示。
		return nil, 0, fmt.Errorf("DataWave 交易所响应解析失败（可能被 Cloudflare 拦截）: %w", err)
	}
	// HTTP 200 也可能是业务错误。只有明确的列表响应才允许覆盖上次目录。
	switch r.Code {
	case "", "200": // 旧版列表不带 code
	case "401", "403":
		return nil, 0, fmt.Errorf("%w（业务码 %s），请在「DataWave 交易所」页重新填写", ErrDataWaveAuth, r.Code)
	default:
		return nil, 0, fmt.Errorf("DataWave 交易所查询失败（业务码 %s）", r.Code)
	}
	if r.Total == nil || *r.Total < 0 || r.Rows == nil {
		return nil, 0, fmt.Errorf("DataWave 交易所列表缺少有效的 total 或 rows，未更新挂单")
	}
	for _, row := range r.Rows {
		if row.ID <= 0 {
			return nil, 0, fmt.Errorf("DataWave 交易所挂单 ID 无效，未更新挂单")
		}
	}
	return r.Rows, *r.Total, nil
}

// ExpireDay 把到期时间截成 MM-DD，解析失败时原样返回。
func (l DataWaveListing) ExpireDay() string {
	if l.ExpireTime == "" {
		return ""
	}
	if t, err := time.Parse("2006-01-02 15:04:05", l.ExpireTime); err == nil {
		return t.Format("01-02")
	}
	return strings.TrimSpace(l.ExpireTime)
}
