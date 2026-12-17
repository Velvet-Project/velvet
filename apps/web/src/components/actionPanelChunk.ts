import { createElement, lazy, type ComponentType } from 'react';

// A first render through React.lazy still suspends after import() has finished.
// Use the resolved component directly when pointer or keyboard intent warmed it.
export function menuChunk<P extends object>(load: () => Promise<{ default: ComponentType<P> }>) {
  let Component: ComponentType<P> = lazy(load);
  const preload = async () => {
    Component = (await load()).default;
  };
  return { render: (props: P) => createElement(Component, props), preload };
}

export const { render: ActionPanel, preload: loadActionPanel } = menuChunk(
  () => import('./ActionPanel')
);
