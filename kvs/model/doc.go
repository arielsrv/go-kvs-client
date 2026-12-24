// Package model contains example value types for the kvs package.
//
// [UserDTO] shows what a stored type needs: exported fields with JSON tags,
// since values are marshaled to JSON before they reach the backend. Real
// applications define their own types instead.
//
//	user := model.NewUserDTO("John", "Doe")
//	user.ID = 42
//
//	err := client.Save("user:42", user)
package model
