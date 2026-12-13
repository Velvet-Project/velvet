import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import BrowseFilterPanel from '../BrowseFilterPanel';

vi.mock('../../hooks/useSharedMediaQuery', () => ({ useSharedMediaQuery: () => true }));

it('contains mobile filter focus and restores the trigger after Escape or Apply', async () => {
  const apply = vi.fn((event: React.FormEvent) => event.preventDefault());
  function Fixture() {
    const trigger = React.useRef<HTMLButtonElement>(null);
    const [open, setOpen] = React.useState(false);
    return (
      <>
        <button ref={trigger} onClick={() => setOpen(true)}>
          Filters
        </button>
        {open && (
          <BrowseFilterPanel
            trigger={trigger}
            close={() => setOpen(false)}
            apply={apply}
            fields={{ kind: 'tag', query: '', sort: 'name', direction: 'asc', parentMode: 'all' }}
          >
            {null}
          </BrowseFilterPanel>
        )}
      </>
    );
  }
  render(<Fixture />);
  const trigger = screen.getByRole('button', { name: 'Filters' });
  trigger.focus();
  fireEvent.click(trigger);
  const input = screen.getByRole('searchbox');
  await waitFor(() => expect(input).toHaveFocus());
  fireEvent.keyDown(input, { key: 'Tab', shiftKey: true });
  expect(screen.getByRole('button', { name: 'Apply filters' })).toHaveFocus();
  fireEvent.keyDown(document.activeElement!, { key: 'Escape' });
  expect(screen.queryByRole('dialog')).toBeNull();
  expect(trigger).toHaveFocus();
  expect(apply).not.toHaveBeenCalled();
  fireEvent.click(trigger);
  fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }));
  expect(apply).toHaveBeenCalledOnce();
  expect(trigger).toHaveFocus();
});
