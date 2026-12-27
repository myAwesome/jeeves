package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

type Client struct {
	baseURL    string
	token      string
	onRequest  func(RequestInfo)
	httpClient *http.Client
}

// RequestInfo describes a finished HTTP request. It deliberately leaves out the
// request body and the auth token, which may hold credentials.
type RequestInfo struct {
	Time     time.Time
	Method   string
	Path     string
	Status   int // 0 if no response was received
	Duration time.Duration
	Size     int    // response body size in bytes
	Err      string // transport error, or the response body of a 4xx/5xx
}

type Comment struct {
	ID     int    `json:"id"`
	Date   string `json:"date"`
	Body   string `json:"body"`
	PostID int    `json:"post_id"`
}

type Period struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type Label struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type Post struct {
	ID       int       `json:"id"`
	Body     string    `json:"body"`
	Date     string    `json:"date"`
	Comments []Comment `json:"comments"`
	Labels   []int     `json:"labels"`
	Periods  []Period  `json:"periods"`
}

type postsResponse struct {
	Data  []Post `json:"data"`
	Total int    `json:"total"`
}

type MonthEntry struct {
	YM    string `json:"ym"`
	Month string `json:"m"`
	Year  string `json:"y"`
	Count int    `json:"count"`
}

type authRequest struct {
	Strategy string `json:"strategy"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

type authResponse struct {
	AccessToken string `json:"accessToken"`
}

// NewClient creates an API client. onRequest, if not nil, is called after every
// HTTP request, possibly from several goroutines at once.
func NewClient(baseURL, token string, onRequest func(RequestInfo)) *Client {
	return &Client{
		baseURL:    baseURL,
		token:      token,
		onRequest:  onRequest,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

func (c *Client) do(method, path string, body interface{}) (*http.Response, error) {
	var rawBody []byte
	var bodyReader io.Reader
	if body != nil {
		var err error
		rawBody, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(rawBody)
	}

	req, err := http.NewRequest(method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", c.token)
	}

	if c.onRequest == nil {
		return c.httpClient.Do(req)
	}

	info := RequestInfo{Time: time.Now(), Method: method, Path: path}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		info.Duration = time.Since(info.Time)
		info.Err = err.Error()
		c.onRequest(info)
		return nil, err
	}

	// Read the whole body so that size and duration cover the full response.
	respBody, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	info.Duration = time.Since(info.Time)
	info.Status = resp.StatusCode
	info.Size = len(respBody)
	if err != nil {
		info.Err = err.Error()
	} else if resp.StatusCode >= 400 {
		info.Err = truncate(string(respBody), 300)
	}
	c.onRequest(info)
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(respBody))
	return resp, nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func (c *Client) Login(email, password string) (string, error) {
	resp, err := c.do("POST", "/authentication", authRequest{
		Strategy: "local",
		Email:    email,
		Password: password,
	})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("login failed (%s)", resp.Status)
	}

	var ar authResponse
	if err := json.NewDecoder(resp.Body).Decode(&ar); err != nil {
		return "", err
	}
	return ar.AccessToken, nil
}

func (c *Client) GetPosts(limit int) ([]Post, error) {
	path := fmt.Sprintf("/posts?$sort[date]=-1&$limit=%d", limit)
	resp, err := c.do("GET", path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get posts failed (%s)", resp.Status)
	}

	var pr postsResponse
	if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
		return nil, err
	}
	return pr.Data, nil
}

func (c *Client) CreatePost(body string, date time.Time) (*Post, error) {
	payload := map[string]any{
		"body": body,
		"date": date.Format("2006-01-02 15:04:05"),
	}

	resp, err := c.do("POST", "/posts", payload)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("create post failed (%s)", resp.Status)
	}

	var post Post
	if err := json.NewDecoder(resp.Body).Decode(&post); err != nil {
		return nil, err
	}
	return &post, nil
}

// searchPageSize is how many posts are requested at a time. The server applies
// a small default when $limit is omitted, so all matches must be paged through.
const searchPageSize = 500

// SearchPosts returns every post whose body contains query.
func (c *Client) SearchPosts(query string) ([]Post, error) {
	var posts []Post
	for {
		page, err := c.searchPage(query, len(posts))
		if err != nil {
			return nil, err
		}
		posts = append(posts, page.Data...)
		if len(page.Data) == 0 || len(posts) >= page.Total {
			return posts, nil
		}
	}
}

func (c *Client) searchPage(query string, skip int) (*postsResponse, error) {
	q := url.QueryEscape("%" + query + "%")
	// Sort by a unique column so pages neither overlap nor miss posts.
	path := fmt.Sprintf("/posts?body[$like]=%s&$sort[id]=1&$limit=%d&$skip=%d", q, searchPageSize, skip)

	resp, err := c.do("GET", path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("search failed (%s)", resp.Status)
	}

	var pr postsResponse
	if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
		return nil, err
	}
	return &pr, nil
}

func (c *Client) GetPostsHistory(month, day string) ([]Post, error) {
	path := fmt.Sprintf("/posts-history?md=%s-%s", month, day)
	resp, err := c.do("GET", path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get posts history failed (%s)", resp.Status)
	}

	var posts []Post
	if err := json.NewDecoder(resp.Body).Decode(&posts); err != nil {
		return nil, err
	}
	return posts, nil
}

func (c *Client) GetHistory() ([]MonthEntry, error) {
	resp, err := c.do("GET", "/posts-history?get=months", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get history failed (%s)", resp.Status)
	}

	var result []MonthEntry
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *Client) UpdatePost(id int, body string, date time.Time) (*Post, error) {
	payload := map[string]any{
		"body": body,
		"date": date.Format("2006-01-02 15:04:05"),
	}

	resp, err := c.do("PATCH", fmt.Sprintf("/posts/%d", id), payload)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("update post failed (%s)", resp.Status)
	}

	var post Post
	if err := json.NewDecoder(resp.Body).Decode(&post); err != nil {
		return nil, err
	}
	return &post, nil
}

func (c *Client) GetLabels() ([]Label, error) {
	resp, err := c.do("GET", "/labels?$limit=100", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get labels failed (%s)", resp.Status)
	}

	var lr struct {
		Data []Label `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&lr); err != nil {
		return nil, err
	}
	return lr.Data, nil
}

func (c *Client) GetPostsByMonth(ym string) ([]Post, error) {
	resp, err := c.do("GET", "/posts-history?ym="+ym, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get posts by month failed (%s)", resp.Status)
	}

	var posts []Post
	if err := json.NewDecoder(resp.Body).Decode(&posts); err != nil {
		return nil, err
	}
	return posts, nil
}
