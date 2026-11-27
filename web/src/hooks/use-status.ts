import { useQuery } from '@tanstack/react-query'
import axios from 'axios'

export interface TrackOption {
  index: number
  name: string
}

export interface GameVersionOption {
  code: number
  name: string
}

export interface SystemStatus {
  system_name: string
  logo: string
  version: string
  password_login_enabled: boolean
  tracks: string[]
  versions: GameVersionOption[]
}

export function useStatus() {
  const query = useQuery<SystemStatus>({
    queryKey: ['system-status'],
    queryFn: async () => {
      const res = await axios.get('/api/status')
      return res.data?.data as SystemStatus
    },
    staleTime: 60_000,
  })
  return {
    status: query.data,
    loading: query.isLoading,
    refetch: query.refetch,
  }
}
