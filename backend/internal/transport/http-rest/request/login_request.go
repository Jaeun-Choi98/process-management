package request

// Login 은 POST /api/login 본문이다.
type Login struct {
	User     string `json:"user" binding:"required"`
	Password string `json:"password" binding:"required"`
}

// UserCreate 는 POST /api/users 본문이다.
type UserCreate struct {
	ID       string `json:"id" binding:"required"`
	Name     string `json:"name" binding:"required"`
	Password string `json:"password" binding:"required"`
}

// UserUpdate 는 PUT /api/users/:key 본문이다. ID · Password 가 비어 있으면 그대로 둔다.
type UserUpdate struct {
	Name     string `json:"name" binding:"required"`
	ID       string `json:"id"`
	Password string `json:"password"`
}
