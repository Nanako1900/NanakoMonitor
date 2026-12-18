import { PUBLIC_WS_PATH } from '../api/public';
import type { PublicMachineSummary } from '../api/types';
import { createLiveStore } from './liveStore';

export const publicLive = createLiveStore<PublicMachineSummary>(PUBLIC_WS_PATH);
