import { Layout } from '../components/Layout';
import { useTitle } from '../lib/hooks';
import { Link } from '../lib/router';

export function NotFound() {
  useTitle('页面不存在');
  return (
    <Layout brand={<Link href="/">NanakoMonitor</Link>}>
      <div className="state">
        <h1>页面不存在</h1>
        <Link className="hit" href="/">
          返回首页
        </Link>
      </div>
    </Layout>
  );
}
