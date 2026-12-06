package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"example.com/flashflow-v1/internal/auth"
	"example.com/flashflow-v1/internal/db/sqlc"
	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/repository/pg"
)

// UserRepository 由消费方（Service 层）定义的极小接口，支持零数据库单测。
type UserRepository interface {
	CreateUser(ctx context.Context, arg sqlc.CreateUserParams) (sqlc.User, error)
	GetUserByEmail(ctx context.Context, email string) (sqlc.User, error)
	GetUserByID(ctx context.Context, id int64) (sqlc.User, error)
}

// AuthResult 登录/注册接口返回给前端的用户信息与双 Token。
type AuthResult struct {
	User   domain.User    `json:"user"`
	Tokens auth.TokenPair `json:"tokens"`
}

// AuthService 负责用户注册、bcrypt 密码登录、Refresh Token 轮转与即时登出黑名单。
type AuthService struct {
	users  UserRepository
	tokens *auth.Manager
}

// NewAuthService 构造认证服务。
func NewAuthService(users UserRepository, tokens *auth.Manager) *AuthService {
	return &AuthService{
		users:  users,
		tokens: tokens,
	}
}

// Register 注册新普通用户（固定赋予 user 角色，绝不信任客户端传入的 role 字段防垂直越权！）。
func (s *AuthService) Register(ctx context.Context, email, username, password string) (AuthResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	username = strings.TrimSpace(username)
	if !strings.Contains(email, "@") || len(email) < 5 || len(username) < 2 {
		return AuthResult{}, fmt.Errorf("%w: invalid email or username", domain.ErrInvalidInput)
	}

	hashed, err := auth.HashPassword(password)
	if err != nil {
		return AuthResult{}, err
	}

	row, err := s.users.CreateUser(ctx, sqlc.CreateUserParams{
		Email:        email,
		Username:     username,
		PasswordHash: hashed,
		Role:         domain.RoleUser,
	})
	if err != nil {
		if pg.IsUniqueViolation(err) {
			return AuthResult{}, domain.ErrEmailAlreadyExists
		}
		return AuthResult{}, pg.TranslateError(err)
	}

	user := mapSQLCUser(row)
	pair, err := s.tokens.IssuePair(ctx, user.ID, user.Role)
	if err != nil {
		return AuthResult{}, err
	}
	return AuthResult{User: user, Tokens: pair}, nil
}

// Login 校验邮箱与 bcrypt 慢哈希密码，签发 Access + Refresh 双 Token。
func (s *AuthService) Login(ctx context.Context, email, password string) (AuthResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	row, err := s.users.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// 安全实践：不区分“邮箱不存在”与“密码错误”，防止黑客枚举已注册账号
			return AuthResult{}, domain.ErrInvalidCredentials
		}
		return AuthResult{}, pg.TranslateError(err)
	}

	if !auth.VerifyPassword(row.PasswordHash, password) {
		return AuthResult{}, domain.ErrInvalidCredentials
	}

	user := mapSQLCUser(row)
	pair, err := s.tokens.IssuePair(ctx, user.ID, user.Role)
	if err != nil {
		return AuthResult{}, err
	}
	return AuthResult{User: user, Tokens: pair}, nil
}

// Refresh 使用 Refresh Token 一次性轮转新双 Token。
func (s *AuthService) Refresh(ctx context.Context, rawRefreshToken string) (auth.TokenPair, error) {
	pair, _, err := s.tokens.RotateRefresh(ctx, rawRefreshToken)
	if err != nil {
		return auth.TokenPair{}, err
	}
	return pair, nil
}

// Logout 将当前 Access Token 加入剩余寿命黑名单，并撤销可选的 Refresh Token。
func (s *AuthService) Logout(ctx context.Context, claims *auth.Claims, rawRefreshToken string) error {
	return s.tokens.Logout(ctx, claims, rawRefreshToken)
}

// GetProfile 获取当前登录用户资料。
func (s *AuthService) GetProfile(ctx context.Context, userID int64) (domain.User, error) {
	row, err := s.users.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.User{}, domain.ErrUnauthorized
		}
		return domain.User{}, pg.TranslateError(err)
	}
	return mapSQLCUser(row), nil
}

func mapSQLCUser(u sqlc.User) domain.User {
	return domain.User{
		ID:           u.ID,
		Email:        u.Email,
		Username:     u.Username,
		PasswordHash: u.PasswordHash,
		Role:         u.Role,
		CreatedAt:    u.CreatedAt,
		UpdatedAt:    u.UpdatedAt,
	}
}
