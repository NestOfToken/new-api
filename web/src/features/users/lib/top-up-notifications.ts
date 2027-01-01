/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { z } from 'zod'

export const maxNotificationRules = 50

const addressSchema = z.email().max(254)

const notificationRule = z.object({
  enabled: z.boolean(),
  user_ids: z
    .array(z.number().int().positive())
    .min(1)
    .max(100)
    .refine((ids) => new Set(ids).size === ids.length),
  emails: z
    .string()
    .transform((value) =>
      value
        .split(/[,，;；\n]/)
        .map((s) => s.trim())
        .filter(Boolean)
    )
    .refine(
      (emails) =>
        emails.length > 0 &&
        emails.length <= 20 &&
        emails.every((email) => addressSchema.safeParse(email).success) &&
        new Set(emails.map((email) => email.toLowerCase())).size ===
          emails.length
    ),
  min_amount: z
    .string()
    .trim()
    .regex(/^\d+(?:\.\d{1,2})?$/)
    .transform(Number)
    .pipe(z.number().max(1e9)),
})

export const notificationSchema = z.object({
  version: z.string().min(1),
  rules: z.array(notificationRule).max(maxNotificationRules),
})
export type NotificationDraft = z.input<typeof notificationSchema>
export type NotificationSettings = z.infer<typeof notificationSchema>
export type NotificationUser = { id: number; username: string }
export type NotificationConfig = NotificationSettings & {
  users: NotificationUser[]
}
