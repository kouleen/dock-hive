package auth

import "golang.org/x/crypto/bcrypt"

// MinPasswordLength 密码最小长度，注册与管理员创建用户共用同一规则。
const MinPasswordLength = 8

// HashPassword 用 bcrypt 生成密码哈希，落库的只有哈希值。
func HashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// CheckPassword 常量时间比对明文密码与哈希；不匹配时返回 error。
func CheckPassword(hashed, plain string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hashed), []byte(plain)) == nil
}
