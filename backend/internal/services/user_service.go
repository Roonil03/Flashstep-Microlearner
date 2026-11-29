package services

import (
	"errors"

	"backend/internal/repositories"

	"golang.org/x/crypto/bcrypt"
)

type UserService struct {
	repo *repositories.UserRepository
}

var ErrInvalidOldPassword = errors.New("invalid old password")

func NewUserService(repo *repositories.UserRepository) *UserService {
	return &UserService{repo: repo}
}

func (s *UserService) ChangePassword(userID, oldPassword, newPassword string) (string, error) {
	user, err := s.repo.GetByID(userID)
	if err != nil {
		return "", err
	}
	if user.IsDeleted {
		return "", errors.New("user not found")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(oldPassword)); err != nil {
		return "", ErrInvalidOldPassword
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	if err := s.repo.UpdatePassword(userID, user.PasswordHash, string(newHash)); err != nil {
		if errors.Is(err, repositories.ErrCredentialsChanged) {
			return "", ErrInvalidOldPassword
		}
		return "", err
	}
	return string(newHash), nil
}

func (s *UserService) DeleteAccount(userID string) error {
	return s.repo.SoftDeleteUser(userID)
}
