export class UserError extends Error {}
export class Rejected extends UserError {}
export function check(ok, reason) {
  if (!ok) throw new UserError(reason)
}
