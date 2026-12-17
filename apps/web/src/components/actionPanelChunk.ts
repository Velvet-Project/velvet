import { lazy } from 'react';

export const loadActionPanel = () => import('./ActionPanel');
export const ActionPanel = lazy(loadActionPanel);
