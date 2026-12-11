/*
 * 引用的对象已经删除（账号、成员、提交）时显示的字：后端在对象删掉之后把引用置空（编号为 null、名字为空串），
 * 页面上不留空白、不报错，统一写这几个字（弱化的样式见 components/app/deleted-ref.tsx）。
 */

/** 被删掉的对象（成员、提交……）。 */
export const DELETED = '已删除'

/** 被删掉的平台账号（提交人、审批人、发起人、审计的操作人……）。 */
export const DELETED_ACCOUNT = '已删除的账号'
