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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'

import { searchNotificationUsers } from '../../api'
import {
  notificationSchema,
  type NotificationSettings,
} from '../../lib/top-up-notifications'
import { UsersPrimaryButtons } from '../users-primary-buttons'
import { UsersProvider } from '../users-provider'

const url = '/api/user/topup/notifications'
const rule = {
  user_ids: [60],
  enabled: true,
  min_amount: 50,
  emails: ['team@example.com'],
}
const users = [
  { id: 60, username: 'alice' },
  { id: 61, username: 'bob' },
  { id: 62, username: 'bob-old', DeletedAt: '2022-01-01' },
]
const entry = 'Top-up notifications'

function renderSettings(
  role: number,
  rules: NotificationSettings['rules'] = []
) {
  useAuthStore.getState().auth.setUser({ id: 1, username: 'operator', role })
  const get = vi.spyOn(api, 'get').mockImplementation(async (path) => ({
    data: {
      success: true,
      data:
        path === url
          ? { rules, version: 'v1', users: users.slice(0, rules.length) }
          : {
              items: users.filter((user) =>
                path.includes('keyword=alice') ? user.id === 60 : user.id !== 60
              ),
            },
    },
  }))
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true } })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <UsersProvider>
        <UsersPrimaryButtons />
      </UsersProvider>
    </QueryClientProvider>
  )
  return { get, put, user: userEvent.setup() }
}

afterEach(() => {
  cleanup()
  useAuthStore.getState().auth.reset()
})

it('hides the entry and never loads recipients for ordinary users', () => {
  const { get } = renderSettings(1)
  expect(screen.queryByRole('button', { name: entry })).not.toBeInTheDocument()
  expect(get).not.toHaveBeenCalled()
})

it('prefers an exact ID outside a full search page and keeps other results when access is denied', async () => {
  const items = Array.from({ length: 50 }, (_, index) => ({
    id: index + 100,
    username: `team60-${index}`,
  }))
  const get = vi.spyOn(api, 'get').mockImplementation(async () => ({
    data: { success: true, data: { items } },
  }))
  get
    .mockResolvedValueOnce({ data: { success: true, data: { items } } })
    .mockResolvedValueOnce({
      data: {
        success: true,
        data: { ...users[0], email: 'private@example.com' },
      },
    })
  expect((await searchNotificationUsers('60'))[0]).toEqual(users[0])
  expect(get).toHaveBeenCalledWith('/api/user/60')
  get
    .mockResolvedValueOnce({ data: { success: true, data: { items } } })
    .mockResolvedValueOnce({ data: { success: false } })
  expect(await searchNotificationUsers('60')).toEqual(items)
})

it('blocks edits on load failure and preserves separate rules after a retry', async () => {
  const second = { ...rule, user_ids: [61], emails: ['owner@example.com'] }
  const { user, get, put } = renderSettings(10, [rule, second])
  get.mockResolvedValueOnce({
    data: { success: false, message: 'Unavailable' },
  })
  await user.click(screen.getByRole('button', { name: entry }))
  expect(await screen.findByText('Unavailable')).toBeVisible()
  expect(
    screen.queryByRole('button', { name: 'Add rule' })
  ).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Save changes' })).toBeDisabled()
  await user.click(screen.getByRole('button', { name: 'Retry' }))
  expect(await screen.findByText('bob (#61)')).toBeVisible()
  await user.click(screen.getAllByRole('switch')[1])
  await user.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith(url, {
      version: 'v1',
      rules: [rule, { ...second, enabled: false }],
    })
  )
})

it('lets an admin find active accounts by name and save multiple users and recipients', async () => {
  const { user, get, put } = renderSettings(10)
  await user.click(screen.getByRole('button', { name: entry }))
  expect(await screen.findByText('No rules yet')).toBeVisible()
  expect(screen.getByRole('button', { name: 'Save changes' })).toBeDisabled()
  await user.click(screen.getByRole('button', { name: 'Add rule' }))
  const input = screen.getByRole('combobox', {
    name: 'Search by username or ID',
  })
  await user.type(input, 'alice')
  await user.click(await screen.findByRole('option', { name: /alice/ }))
  await user.type(input, 'bob')
  expect(await screen.findByRole('option', { name: 'bob (#61)' })).toBeVisible()
  expect(
    screen.queryByRole('option', { name: /bob-old/ })
  ).not.toBeInTheDocument()
  await user.keyboard('{ArrowDown}{Enter}')
  await user.click(screen.getByLabelText('Recipient emails'))
  expect(get).toHaveBeenCalledWith(
    expect.stringContaining('/api/user/search?keyword=bob')
  )
  expect(screen.getByText('alice (#60)')).toBeVisible()
  expect(screen.getByText('bob (#61)')).toBeVisible()
  await user.type(
    screen.getByLabelText('Recipient emails'),
    'one@example.com, two@example.com'
  )
  expect(screen.getByLabelText('Recipient emails')).toHaveClass(
    'min-w-0',
    'wrap-anywhere'
  )
  const minimum = screen.getByLabelText('Minimum order amount')
  await user.clear(minimum)
  await user.type(minimum, '120.50')
  await user.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith(url, {
      version: 'v1',
      rules: [
        {
          enabled: true,
          user_ids: [60, 61],
          emails: ['one@example.com', 'two@example.com'],
          min_amount: 120.5,
        },
      ],
    })
  )
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

it('keeps invalid rules editable without sending them', async () => {
  const { user, put } = renderSettings(100)
  await user.click(screen.getByRole('button', { name: entry }))
  await user.click(await screen.findByRole('button', { name: 'Add rule' }))
  await user.type(screen.getByLabelText('Recipient emails'), 'bad')
  await user.type(screen.getByLabelText('Minimum order amount'), '.123')
  await user.click(screen.getByRole('button', { name: 'Save changes' }))
  expect(await screen.findAllByRole('alert')).toHaveLength(3)
  expect(screen.getByRole('combobox')).toBeInvalid()
  expect(screen.getByLabelText('Recipient emails')).toBeInvalid()
  expect(screen.getByLabelText('Minimum order amount')).toBeInvalid()
  expect(put).not.toHaveBeenCalled()
})

it('keeps a disabled rule draft on server rejection and confirms removing the last rule', async () => {
  const { user, put } = renderSettings(100, [rule])
  put.mockResolvedValueOnce({ data: { success: false, message: 'Conflict' } })
  await user.click(screen.getByRole('button', { name: entry }))
  expect(await screen.findByText('alice (#60)')).toBeVisible()
  await user.click(screen.getByRole('switch', { name: 'Enabled' }))
  await user.click(screen.getByRole('button', { name: 'Save changes' }))
  expect(await screen.findByText('Conflict')).toBeVisible()
  expect(put).toHaveBeenCalledWith(url, {
    version: 'v1',
    rules: [{ ...rule, enabled: false }],
  })
  expect(screen.getByRole('switch')).not.toBeChecked()
  await user.click(screen.getByRole('button', { name: 'Delete rule' }))
  await user.click(await screen.findByRole('button', { name: 'Delete' }))
  expect(await screen.findByText('No rules yet')).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() =>
    expect(put).toHaveBeenLastCalledWith(url, { version: 'v1', rules: [] })
  )
})

it('prevents duplicates and limits the size of each rule and the full set', () => {
  const draft = { ...rule, emails: 'team@example.com', min_amount: '0' }
  const input = { version: '0', rules: [draft] }
  expect(notificationSchema.safeParse(input).success).toBe(true)
  for (const changes of [
    { emails: 'team@example.com,TEAM@example.com' },
    { emails: `${'x'.repeat(260)}@example.com` },
    {
      emails: Array.from(
        { length: 21 },
        (_, index) => `a${index}@example.com`
      ).join(','),
    },
    { user_ids: Array.from({ length: 101 }, (_, index) => index + 1) },
    { user_ids: [60, 60] },
    { min_amount: '1000000000.01' },
    { min_amount: '-1' },
  ]) {
    expect(
      notificationSchema.safeParse({
        ...input,
        rules: [{ ...draft, ...changes }],
      }).success
    ).toBe(false)
  }
  expect(
    notificationSchema.safeParse({
      ...input,
      rules: Array.from({ length: 51 }, () => draft),
    }).success
  ).toBe(false)
})
