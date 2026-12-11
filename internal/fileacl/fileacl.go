// Package fileacl 把文件、目录的访问权限收紧到只有当前用户，并判断现在的权限是不是比这宽。
//
// Unix 上就是权限位：文件 0600、目录 0700。Windows 上权限位不起作用，文件继承所在目录的访问控制：解压到 C:\ 根下新建的
// 目录时，"Authenticated Users"（这台电脑上的所有账号）能读写。这里给它设一条显式的 DACL：只允许当前用户和 SYSTEM，
// 去掉从上级继承来的条目。
package fileacl

// RestrictedTo 是收紧之后还能访问的是谁（给人看的提示用）。
const RestrictedTo = restrictedTo
