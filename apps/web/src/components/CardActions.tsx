import { useCardMenu, type MenuProps } from './useCardMenu';
export default function CardActions(props: MenuProps) {
  const menu = useCardMenu();
  return menu.render(props.title, props);
}
