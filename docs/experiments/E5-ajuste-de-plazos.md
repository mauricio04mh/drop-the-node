# E5 · Ajuste de cuatro valores con medidas

Cuatro parámetros de `decisions.md` eran valores de partida o se midieron sin red: `DTN_STORE_LOST_SECONDS`, `DTN_MIN_WRITE_MBPS`, `DTN_HEDGE_MIN_MS` y `DTN_RETRY_BUDGET`. Aquí se mide cada uno en los cinco nodos, con y sin retraso de red.

Las predicciones se escribieron **antes** de medir, en su propio commit. Se conocían ya los resultados de E4.

## Escenario

Cinco nodos (S = 5, N = 3) con `cluster.sh`. El retraso se añade a todo lo que envían los nodos, así que alarga cada ida y vuelta en esa cantidad: **0**, **20 ms** (nodos en una misma región) y **80 ms** (nodos en continentes distintos). En los casos «con un almacén lento», uno de ellos añade 300 ms más.

| Parámetro | Valores probados | Carga | Qué se mide |
|---|---|---|---|
| `DTN_HEDGE_MIN_MS` | 0, 5, 10, 20, 50, 100 | Clientes recién conectados que leen una pista de 60 s con 8 lecturas a la vez, como al empezar a reproducir. De uno en uno, y 8 a la vez. Con todos los almacenes sanos y con uno lento | Peticiones de más por lectura; latencia p50 y p99 |
| `DTN_RETRY_BUDGET` | 0; 0,1; 0,2; 0,5; 1 | 32 clientes con 8 lecturas en curso cada uno (sobrecarga), y un cliente con 8 lecturas en curso y un almacén lento | Intentos por lectura, lecturas por segundo, latencia p99 |
| `DTN_MIN_WRITE_MBPS` | 2,5; 5; 10; 20; 40 | Escrituras de 32 KiB, 1, 10 y 50 MiB en un almacén, de una en una; y 64 escrituras de 32 KiB a la vez, como 8 subidas | Cuánto tarda cada una. Con esa distribución se calcula cuántas superarían el plazo con cada valor |
| `DTN_STORE_LOST_SECONDS` | 15, 30, 60, 120 | Un almacén se reinicia, se apaga 10 s, se apaga 40 s o no vuelve | Bytes copiados y tiempo hasta volver a tener 3 copias de todo |

## Predicción

| Medida | Predicción | Por qué |
|---|---|---|
| Duplicación al arrancar, sin retraso | Con mínimo 0, más del doble de peticiones de más que con 20. De 20 a 100, casi igual | Un fragmento llega en pocos ms y la ráfaga del arranque lo retrasa a 10–20 ms |
| Mínimo de duplicación con 80 ms de retraso | Da igual entre 0 y 50 | El retraso adaptativo parte de la latencia medida, que ya supera los 80 ms |
| Un almacén lento, sin retraso en los demás | La latencia p99 crece con el mínimo: con 100, unos 80 ms más que con 20 | Es lo que se espera antes de pedir a otro |
| Presupuesto en sobrecarga | Más presupuesto, más intentos por lectura y menos lecturas servidas; entre 0 y 0,2, poca diferencia | E4: sin límite se sirve un 25–41 % menos |
| Presupuesto con un almacén lento | Con 0, el p99 es claramente peor que con 0,2. Por encima de 0,2 no mejora | Un almacén lento es 1 de 5, así que hay que duplicar como mucho el 20 % de las lecturas, y pronto pasa a sospechoso |
| Escrituras de una en una, sin retraso | Todas dentro del plazo con 10 MB/s, y también con 40 | El disco y la red de la máquina superan los 100 MB/s |
| Escrituras grandes con 80 ms | 50 MiB no llega a 40 MB/s, pero sí a 10 | TCP necesita varias idas y vueltas para acelerar |
| 64 escrituras pequeñas a la vez | Algunas superan el plazo con cualquiera de los valores | A 32 KiB, 10 MB/s añaden 3 ms a un plazo de 200 ms: manda `DTN_TIMEOUT_MIN_MS` |
| Almacén perdido: copias | Ninguna si vuelve antes del plazo; una copia de lo que guardaba si tarda más | Así está diseñado |
| Almacén perdido: tiempo hasta 3 copias | El plazo, más entre 5 y 40 s | Un sondeo de 5 s y como mucho una ronda de 30 s |
| Velocidad de la reparación | Por encima de 20 MB/s sin retraso y menor con 80 ms | Copia de dos en dos y con comprobación del hash |

## Configuración

Los demás parámetros, con su valor por defecto. Para repetirlo, desde `native/`:

```bash
make tune
```
