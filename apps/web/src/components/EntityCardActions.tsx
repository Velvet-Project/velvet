import React, { lazy } from 'react';
import CardActions from './CardActions';

const EntityMenu = lazy(() => import('./EntityMenu'));

export default function EntityCardActions(
  props: Omit<React.ComponentProps<typeof EntityMenu>, 'close'>
) {
  return (
    <CardActions title={props.name} className="absolute end-0 bottom-2">
      {(close) => <EntityMenu {...props} close={close} />}
    </CardActions>
  );
}
