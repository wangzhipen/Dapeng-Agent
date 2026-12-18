package backup

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

// S3 把备份传到 S3 兼容的对象存储（AWS S3、华为云 OBS、阿里云 OSS、腾讯云 COS、MinIO 等），
// 这样服务器本身出问题时备份还在。只用到 PUT / GET（列出）/ DELETE 三个接口，签名是 AWS Signature V4。
type S3 struct {
	Endpoint  string // 例如 https://obs.cn-north-4.myhuaweicloud.com、http://minio:9000
	Region    string // 签名用的区域，例如 cn-north-4；不清楚时用 us-east-1
	Bucket    string
	Prefix    string // 对象名前缀，例如 dapeng-agent/
	AccessKey string
	SecretKey string
	// VirtualHost 为 true 时用 https://bucket.endpoint/key 的形式访问（OBS、OSS、COS 要求这种），否则用 https://endpoint/bucket/key（MinIO 默认）。
	VirtualHost bool
	Client      *http.Client
	now         func() time.Time
}

// Enabled 表示配置完整，可以上传。
func (s *S3) Enabled() bool {
	return s != nil && s.Endpoint != "" && s.Bucket != "" && s.AccessKey != "" && s.SecretKey != ""
}

func (s *S3) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

func (s *S3) region() string {
	if s.Region == "" {
		return "us-east-1"
	}
	return s.Region
}

// Key 返回备份文件在对象存储里的对象名。
func (s *S3) Key(name string) string {
	p := strings.Trim(s.Prefix, "/")
	if p == "" {
		return name
	}
	return p + "/" + name
}

// Where 是给人看的位置，例如 s3://bucket/dapeng-agent/。
func (s *S3) Where() string {
	return "s3://" + s.Bucket + "/" + s.Key("")
}

// objectURL 返回对象（key 为空时是桶）的地址。
func (s *S3) objectURL(key string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(s.Endpoint, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("对象存储地址 %q 不对，应该类似 https://obs.cn-north-4.myhuaweicloud.com", s.Endpoint)
	}
	if s.VirtualHost {
		u.Host = s.Bucket + "." + u.Host
		u.Path = "/" + key
	} else {
		u.Path = "/" + s.Bucket + "/" + key
	}
	return u, nil
}

// Upload 把本地文件传到对象存储，对象名是文件名（加上前缀）。
func (s *S3) Upload(ctx context.Context, file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	key := s.Key(path.Base(strings.ReplaceAll(file, `\`, "/")))
	u, err := s.objectURL(key)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), f)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/gzip")
	if _, err := s.do(req, hex.EncodeToString(h.Sum(nil)), nil); err != nil {
		return "", err
	}
	return key, nil
}

// List 列出对象存储里的备份，新的在前。
func (s *S3) List(ctx context.Context) ([]File, error) {
	var out []File
	token := ""
	for page := 0; page < 50; page++ {
		u, err := s.objectURL("")
		if err != nil {
			return nil, err
		}
		q := url.Values{"list-type": {"2"}, "prefix": {s.Key(filePrefix)}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		u.RawQuery = q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		var res struct {
			Contents []struct {
				Key          string    `xml:"Key"`
				Size         int64     `xml:"Size"`
				LastModified time.Time `xml:"LastModified"`
			} `xml:"Contents"`
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
		}
		if _, err := s.do(req, emptySHA256, &res); err != nil {
			return nil, err
		}
		for _, c := range res.Contents {
			name := path.Base(c.Key)
			if !strings.HasPrefix(name, filePrefix) || !strings.HasSuffix(name, fileSuffix) {
				continue
			}
			t, err := time.Parse("20060102-150405", strings.TrimSuffix(strings.TrimPrefix(name, filePrefix), fileSuffix))
			if err != nil {
				t = c.LastModified.UTC()
			}
			out = append(out, File{Name: name, Bytes: c.Size, CreatedAt: t})
		}
		if !res.IsTruncated || res.NextContinuationToken == "" {
			break
		}
		token = res.NextContinuationToken
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out, nil
}

// Delete 删除一个备份对象。
func (s *S3) Delete(ctx context.Context, name string) error {
	u, err := s.objectURL(s.Key(name))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u.String(), nil)
	if err != nil {
		return err
	}
	_, err = s.do(req, emptySHA256, nil)
	return err
}

// Prune 只保留最新的 keep 个备份，返回删掉的个数。keep 小于等于 0 时不删。
func (s *S3) Prune(ctx context.Context, keep int) (int, error) {
	if keep <= 0 {
		return 0, nil
	}
	files, err := s.List(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, f := range files[min(keep, len(files)):] {
		if err := s.Delete(ctx, f.Name); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// do 签名并发送请求；out 不为空时把返回的 XML 解析进去。
func (s *S3) do(req *http.Request, payloadHash string, out any) (*http.Response, error) {
	s.sign(req, payloadHash)
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上对象存储：%w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		}
		_ = xml.Unmarshal(body, &e)
		msg := strings.TrimSpace(e.Code + " " + e.Message)
		if msg == "" {
			msg = strings.TrimSpace(string(body))
			if len(msg) > 200 {
				msg = msg[:200]
			}
		}
		return resp, fmt.Errorf("对象存储返回 %d：%s", resp.StatusCode, msg)
	}
	if out != nil {
		if err := xml.Unmarshal(body, out); err != nil {
			return resp, errors.New("对象存储返回的列表看不懂：" + err.Error())
		}
	}
	return resp, nil
}

// sign 按 AWS Signature V4 给请求签名（签 host、x-amz-*、content-type、range 这些头）。
func (s *S3) sign(req *http.Request, payloadHash string) {
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	t := now().UTC()
	amzDate := t.Format("20060102T150405Z")
	day := t.Format("20060102")
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	headers := map[string]string{"host": req.URL.Host}
	for k, v := range req.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-") || lk == "content-type" || lk == "range" || lk == "content-md5" {
			headers[lk] = strings.TrimSpace(strings.Join(v, ","))
		}
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, k := range names {
		ch.WriteString(k + ":" + headers[k] + "\n")
	}
	signed := strings.Join(names, ";")

	canonical := strings.Join([]string{
		req.Method,
		uriEncode(req.URL.Path, false),
		canonicalQuery(req.URL.Query()),
		ch.String(),
		signed,
		payloadHash,
	}, "\n")
	scope := day + "/" + s.region() + "/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hexSHA256(canonical)

	k := hmacSHA256([]byte("AWS4"+s.SecretKey), day)
	k = hmacSHA256(k, s.region())
	k = hmacSHA256(k, "s3")
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+s.AccessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	return strings.Join(parts, "&")
}

// uriEncode 按 SigV4 的规则编码：只保留 A-Z a-z 0-9 - _ . ~，路径里的 / 不编码。
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func hexSHA256(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}
