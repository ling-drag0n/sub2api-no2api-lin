package admin

import (
	"context"
	"net/mail"
	"strings"
	"unicode"

	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
)

// AccountEmailFields 仅包含复制邮箱所需的候选字段，不加载整份账号或凭据。
type AccountEmailFields struct {
	EmailAddress, ExtraEmail, CredentialEmail, Name string
}

type AccountEmailCandidates struct {
	ID           int64
	Self, Parent AccountEmailFields
}

type AccountEmail struct {
	ID    int64  `json:"id"`
	Email string `json:"email"`
}

type AccountEmailRepository interface {
	ListAccountEmailCandidates(ctx context.Context, ids []int64) ([]AccountEmailCandidates, error)
}

type AccountEmailService struct {
	repo AccountEmailRepository
}

func NewAccountEmailService(repo AccountEmailRepository) *AccountEmailService {
	return &AccountEmailService{repo: repo}
}

func (s *AccountEmailService) Batch(ctx context.Context, ids []int64) ([]AccountEmail, error) {
	invalid := func() error {
		return infraerrors.BadRequest("INVALID_ACCOUNT_EMAIL_IDS", "account_ids must contain between 1 and 500 positive integers")
	}
	if len(ids) == 0 || len(ids) > 500 {
		return nil, invalid()
	}
	selected := make([]int64, 0, len(ids))
	byID := make(map[int64]AccountEmail, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, invalid()
		}
		if _, seen := byID[id]; !seen {
			byID[id] = AccountEmail{}
			selected = append(selected, id)
		}
	}
	rows, err := s.repo.ListAccountEmailCandidates(ctx, selected)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		byID[row.ID] = AccountEmail{ID: row.ID, Email: row.email()}
	}
	// 按首次勾选顺序输出，缺失的账号跳过，存在但没有有效邮箱的账号保留空值。
	items := make([]AccountEmail, 0, len(selected))
	for _, id := range selected {
		if item := byID[id]; item.ID != 0 {
			items = append(items, item)
		}
	}
	return items, nil
}

func (row AccountEmailCandidates) email() string {
	// 影子回查母账号时，与单独勾选母账号使用同一套字段优先级。
	for _, fields := range []AccountEmailFields{row.Self, row.Parent} {
		for _, value := range []string{fields.EmailAddress, fields.ExtraEmail, fields.CredentialEmail} {
			if email := singleAccountEmail(value); email != "" {
				return email
			}
		}
	}
	if email := singleAccountEmail(row.Parent.Name); email != "" {
		return email
	}
	return singleAccountEmail(row.Self.Name)
}

// 只接受整个字段为单个邮箱，不从说明、显示名或多行文本中截取子串。
func singleAccountEmail(value string) string {
	value = strings.TrimSpace(value)
	_, host, ok := strings.Cut(value, "@")
	if !ok || !strings.Contains(host, ".") || len(value) > 254 || strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return ""
	}
	if address, err := mail.ParseAddress(value); err == nil && address.Address == value {
		return value
	}
	return ""
}
