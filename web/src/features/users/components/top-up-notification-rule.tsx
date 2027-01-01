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
import { Delete02Icon } from '@hugeicons/core-free-icons'
import { HugeiconsIcon } from '@hugeicons/react'
import { useQuery } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { Controller, type UseFormReturn } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { MultiSelect } from '@/components/multi-select'
import { Button } from '@/components/ui/button'
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldSet,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { useDebounce } from '@/hooks/use-debounce'

import { searchNotificationUsers } from '../api'
import type {
  NotificationDraft,
  NotificationSettings,
  NotificationUser,
} from '../lib/top-up-notifications'

interface RuleProps {
  index: number
  form: UseFormReturn<NotificationDraft, unknown, NotificationSettings>
  names: ReadonlyMap<number, string>
  disabled: boolean
  onDelete: () => void
}

export function TopUpNotificationRule(props: RuleProps) {
  const { t } = useTranslation()
  const id = useId()
  const prefix = `rules.${props.index}` as const
  const errors = props.form.formState.errors.rules?.[props.index]
  const [search, setSearch] = useState('')
  const keyword = useDebounce(search.trim(), 250)
  const results = useQuery({
    queryKey: ['top-up-user-search', keyword],
    enabled: keyword !== '' && keyword === search.trim(),
    gcTime: 0,
    queryFn: () => searchNotificationUsers(keyword),
  })
  // Retain labels for picked users across searches, without storing full account data.
  const [picked, setPicked] = useState<NotificationUser[]>([])
  const names = new Map(
    [...picked, ...(results.data ?? [])].map((user) => [user.id, user.username])
  )
  let emptyText = t('Search by username or ID')
  if (search.trim()) {
    emptyText =
      results.isPending || keyword !== search.trim()
        ? t('Loading...')
        : t('No matching items')
    if (results.isError) emptyText = t('Failed to search users')
  }
  return (
    <FieldSet
      aria-labelledby={id}
      className='min-w-0 rounded-xl border p-4'
      disabled={props.disabled}
    >
      <div className='flex flex-wrap items-center gap-3'>
        <h3 id={id} className='me-auto text-sm font-medium'>
          {t('Rule {{number}}', { number: props.index + 1 })}
        </h3>
        <FieldLabel htmlFor={`${id}-enabled`}>
          {t('Enabled')}
          <Controller
            control={props.form.control}
            name={`${prefix}.enabled`}
            render={({ field }) => (
              <Switch
                id={`${id}-enabled`}
                checked={field.value}
                onCheckedChange={field.onChange}
                disabled={props.disabled}
              />
            )}
          />
        </FieldLabel>
        <Button
          type='button'
          size='icon-sm'
          variant='ghost'
          aria-label={t('Delete rule')}
          onClick={props.onDelete}
        >
          <HugeiconsIcon icon={Delete02Icon} aria-hidden />
        </Button>
      </div>
      <FieldGroup className='gap-4'>
        <Controller
          control={props.form.control}
          name={`${prefix}.user_ids`}
          render={({ field, fieldState }) => {
            const matches = keyword === search.trim() ? results.data : undefined
            const ids = new Set([
              ...field.value,
              ...(matches ?? []).map((u) => u.id),
            ])
            return (
              <Field data-invalid={fieldState.invalid}>
                <FieldLabel htmlFor={`${id}-users`}>{t('Users')}</FieldLabel>
                <MultiSelect
                  id={`${id}-users`}
                  className='[&_[data-slot=combobox-chip]]:max-w-full'
                  inputRef={field.ref}
                  disabled={props.disabled}
                  aria-invalid={fieldState.invalid}
                  aria-describedby={
                    fieldState.invalid ? `${id}-users-error` : undefined
                  }
                  placeholder={t('Search by username or ID')}
                  emptyText={emptyText}
                  options={[...ids].map((userId) => ({
                    value: String(userId),
                    label: `${names.get(userId) ?? props.names.get(userId) ?? t('Deleted user')} (#${userId})`,
                  }))}
                  selected={field.value.map(String)}
                  maxVisibleChips={5}
                  onSearchChange={setSearch}
                  onChange={(values) => {
                    const selected = values.map(Number)
                    setPicked(
                      selected.flatMap((id) => {
                        const username = names.get(id)
                        return username ? [{ id, username }] : []
                      })
                    )
                    field.onChange(selected)
                  }}
                />
                {fieldState.invalid && (
                  <FieldError id={`${id}-users-error`}>
                    {t('Select 1 to 100 users.')}
                  </FieldError>
                )}
              </Field>
            )
          }}
        />
        <div className='grid grid-cols-1 gap-4 sm:grid-cols-[minmax(0,1.5fr)_minmax(0,1fr)]'>
          <Field className='min-w-0' data-invalid={!!errors?.emails}>
            <FieldLabel htmlFor={`${id}-emails`}>
              {t('Recipient emails')}
            </FieldLabel>
            <Textarea
              id={`${id}-emails`}
              className='max-h-32 min-w-0 wrap-anywhere'
              rows={2}
              spellCheck={false}
              placeholder='ops@example.com, finance@example.com'
              aria-invalid={!!errors?.emails}
              aria-describedby={`${id}-emails-info`}
              {...props.form.register(`${prefix}.emails`)}
            />
            {errors?.emails ? (
              <FieldError id={`${id}-emails-info`}>
                {t('Enter 1 to 20 distinct, valid email addresses.')}
              </FieldError>
            ) : (
              <FieldDescription id={`${id}-emails-info`}>
                {t('Separate addresses with commas or new lines.')}
              </FieldDescription>
            )}
          </Field>
          <Field data-invalid={!!errors?.min_amount}>
            <FieldLabel htmlFor={`${id}-amount`}>
              {t('Minimum order amount')}
            </FieldLabel>
            <Input
              id={`${id}-amount`}
              inputMode='decimal'
              aria-invalid={!!errors?.min_amount}
              aria-describedby={`${id}-amount-info`}
              {...props.form.register(`${prefix}.min_amount`)}
            />
            {errors?.min_amount ? (
              <FieldError id={`${id}-amount-info`}>
                {t('Enter 0 to 1,000,000,000 with up to two decimal places.')}
              </FieldError>
            ) : (
              <FieldDescription id={`${id}-amount-info`}>
                {t('No currency conversion. Use 0 for all amounts.')}
              </FieldDescription>
            )}
          </Field>
        </div>
      </FieldGroup>
    </FieldSet>
  )
}
